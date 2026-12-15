package tui

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"m31labs.dev/buckley/pkg/conversation"
	"m31labs.dev/buckley/pkg/ui/shadowgit"
)

// maxUndoDepth caps how many turns /undo can walk back, bounding both
// memory (retained message slices) and the live handle's retained trees.
const maxUndoDepth = 20

// undoShadowGitTimeout bounds every shadow-git snapshot/restore call made
// from the undo paths so a hung git subprocess cannot wedge a turn or a
// user-invoked /undo or /redo indefinitely.
const undoShadowGitTimeout = 30 * time.Second

// undoTimeoutContext returns a bounded context for a shadow-git call.
// Callers must invoke the returned cancel func.
func undoTimeoutContext() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), undoShadowGitTimeout)
}

// turnBoundary is the state beginTurnUndo captures at the start of a turn,
// consumed by finishTurnUndo once the turn (streaming, tool loop) settles.
type turnBoundary struct {
	store           *shadowgit.Store
	beforeTree      string
	messagesBefore  int
	historyVersion  uint64
	appendedBefore  uint64
	previousMessage conversation.MessageCursor
	captureErr      error
}

// sessionUndoStore lazily resolves and caches sess's shadow-git store. It
// returns nil, without retrying, once workDir is confirmed not to be a git
// repository, so /undo stays a fast no-op there instead of shelling out to
// git on every turn.
// sessionUndoStore lazily resolves and caches sess's shadow-git store. It
// returns nil without retrying once workDir is confirmed not to be a git
// repository, so /undo stays a fast no-op there instead of shelling out to
// git on every turn. Transient shadow-git errors do not mark the session
// checked, so a later turn retries instead of losing undo permanently.
func (c *Controller) sessionUndoStore(sess *SessionState) *shadowgit.Store {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.undoStoresClosed {
		return nil
	}
	if sess.undoStoreChecked {
		return sess.undoStore
	}
	store, err := shadowgit.New(c.workDir, sess.ID, shadowgit.WithCaptureLimit(c.cfg.Resources.UndoCaptureBytes))
	if err != nil {
		if errors.Is(err, shadowgit.ErrNotAGitRepo) {
			sess.undoStoreChecked = true
		}
		return nil
	}
	sess.undoStoreChecked = true
	sess.undoStore = store
	return store
}

// beginTurnUndo records the pre-turn message count and worktree tree, and
// clears sess.redoStack: starting a new turn discards any pending redo
// history, matching standard undo/redo branch-discard semantics.
func (c *Controller) beginTurnUndo(sess *SessionState) turnBoundary {
	c.mu.Lock()
	messagesBefore := len(sess.Conversation.Messages)
	historyVersion := sess.historyVersion
	appendedBefore := sess.Conversation.AppendCount()
	var previousMessage conversation.MessageCursor
	if messagesBefore > 0 {
		previousMessage = sess.Conversation.Messages[messagesBefore-1].Cursor()
	}
	sess.redoStack = nil
	c.mu.Unlock()

	store := c.sessionUndoStore(sess)
	boundary := turnBoundary{store: store, messagesBefore: messagesBefore, historyVersion: historyVersion,
		appendedBefore: appendedBefore, previousMessage: previousMessage}
	if store == nil {
		return boundary
	}
	treeCtx, cancel := undoTimeoutContext()
	defer cancel()
	tree, err := store.WriteTree(treeCtx)
	if err != nil {
		boundary.captureErr = err
		return boundary
	}
	boundary.beforeTree = tree
	return boundary
}

// finishTurnUndo closes out a turn started by beginTurnUndo: it snapshots
// the post-turn worktree, retains the supported undo/redo trees, and pushes
// an undo record when the turn appended conversation messages.
func (c *Controller) finishTurnUndo(sess *SessionState, boundary turnBoundary) {
	if boundary.store == nil {
		return
	}
	if boundary.captureErr != nil {
		c.releaseFailedUndoCapture(sess, boundary.store, boundary.captureErr)
		return
	}
	if boundary.beforeTree == "" {
		return
	}
	ctx, cancel := undoTimeoutContext()
	defer cancel()
	c.mu.Lock()
	_ = c.boundSessionWorkingSetLocked(sess)
	start, valid := undoTurnStart(sess, boundary)
	if !valid || len(sess.Conversation.Messages) <= start {
		trees := undoTrees(sess.undoStack, sess.redoStack)
		c.mu.Unlock()
		_ = boundary.store.RetainTrees(ctx, trees)
		return
	}
	c.mu.Unlock()
	afterTree, err := boundary.store.WriteTree(ctx)
	if err != nil {
		c.releaseFailedUndoCapture(sess, boundary.store, err)
		return
	}

	c.mu.Lock()
	start, valid = undoTurnStart(sess, boundary)
	if !valid {
		trees := undoTrees(sess.undoStack, sess.redoStack)
		c.mu.Unlock()
		_ = boundary.store.RetainTrees(ctx, trees)
		return
	}
	messagesAfter := len(sess.Conversation.Messages)
	if messagesAfter <= start {
		trees := undoTrees(sess.undoStack, sess.redoStack)
		c.mu.Unlock()
		_ = boundary.store.RetainTrees(ctx, trees)
		return
	}
	messages := append([]conversation.Message(nil), sess.Conversation.Messages[start:]...)
	record := turnUndoRecord{
		beforeTree: boundary.beforeTree,
		afterTree:  afterTree,
		messages:   messages,
	}

	records := append(append([]turnUndoRecord(nil), sess.undoStack...), record)
	if len(records) > maxUndoDepth {
		excess := len(records) - maxUndoDepth
		clear(records[:excess])
		records = records[excess:]
	}
	limit := sessionWorkingMemoryBytes(c.cfg) / 4
	for limit > 0 && len(records) > 0 && undoMemoryBytes(records) > limit {
		records[0] = turnUndoRecord{}
		records = records[1:]
	}
	diskLimit := c.cfg.Resources.UndoStorageBytes
	diskEvicted := false
	for {
		committed, err := boundary.store.RetainTreesWithinLimit(ctx, undoTrees(records, sess.redoStack), diskLimit)
		if errors.Is(err, shadowgit.ErrStorageLimit) && len(records) > 0 {
			records[0] = turnUndoRecord{}
			records = records[1:]
			diskEvicted = true
			continue
		}
		if committed {
			// Publish under the controller lock before another operation can use
			// records whose private objects were just collected.
			sess.undoStack = records
		}
		c.mu.Unlock()
		if err != nil {
			slog.WarnContext(ctx, "Could not retain undo snapshots", "error", err, "committed", committed)
			c.app.AddMessage("Undo snapshot retention failed; completed work is preserved. Check Buckley logs.", "system")
		} else if diskEvicted && len(records) == 0 {
			c.app.AddMessage("Completed work saved. Undo is unavailable for this turn because its snapshots exceed the undo storage budget.", "system")
		}
		return
	}
}

func (c *Controller) releaseFailedUndoCapture(sess *SessionState, store *shadowgit.Store, captureErr error) {
	ctx, cancel := undoTimeoutContext()
	defer cancel()
	c.mu.Lock()
	_ = c.boundSessionWorkingSetLocked(sess)
	err := store.RetainTrees(ctx, undoTrees(sess.undoStack, sess.redoStack))
	c.mu.Unlock()
	slog.WarnContext(ctx, "Could not capture undo snapshot", "error", captureErr, "cleanup_error", err)
	if errors.Is(captureErr, shadowgit.ErrCaptureLimit) {
		c.app.AddMessage("Completed work is preserved. Undo is unavailable for this turn because snapshot inputs exceed resources.undo_capture_bytes.", "system")
	} else {
		c.app.AddMessage("Undo snapshot capture failed; completed work is preserved. Check Buckley logs.", "system")
	}
}

func undoTurnStart(sess *SessionState, boundary turnBoundary) (int, bool) {
	conv := sess.Conversation
	if sess.historyVersion != boundary.historyVersion || conv.AppendCount() < boundary.appendedBefore {
		return 0, false
	}
	start := boundary.messagesBefore
	if boundary.messagesBefore > 0 && boundary.previousMessage != (conversation.MessageCursor{}) {
		index := conv.MessageIndex(boundary.previousMessage)
		if index < 0 {
			return 0, false
		}
		start = index + 1
	}
	if start > len(conv.Messages) || uint64(len(conv.Messages)-start) != conv.AppendCount()-boundary.appendedBefore {
		return 0, false
	}
	for _, msg := range conv.Messages[start:] {
		if msg.Cursor() == (conversation.MessageCursor{}) {
			return 0, false
		}
	}
	return start, true
}

func undoMessageRange(conv *conversation.Conversation, messages []conversation.Message) (int, int, bool) {
	if conv == nil || len(messages) == 0 {
		return 0, 0, false
	}
	start := conv.MessageIndex(messages[0].Cursor())
	end := start + len(messages)
	if start < 0 || end > len(conv.Messages) {
		return 0, 0, false
	}
	for i, msg := range messages {
		if msg.Cursor() != conv.Messages[start+i].Cursor() {
			return 0, 0, false
		}
	}
	return start, end, true
}

// sameTurnUndoRecord reports whether two records describe the same turn:
// identical bracketing trees and the same appended message cursors. Undo
// and redo use it to confirm, after releasing c.mu for the file restore,
// that the record they captured is still the one on top of its stack.
func sameTurnUndoRecord(a, b turnUndoRecord) bool {
	if a.beforeTree != b.beforeTree || a.afterTree != b.afterTree || len(a.messages) != len(b.messages) {
		return false
	}
	for i := range a.messages {
		if a.messages[i].Cursor() != b.messages[i].Cursor() {
			return false
		}
	}
	return true
}

// Keep a contiguous suffix of turns whose messages still exist in the working
// view. Redo payloads are independent of that view and keep their own budget.
func (c *Controller) pruneUndoHistoryLocked(sess *SessionState) {
	records := sess.undoStack
	kept, previousEnd := 0, -1
	for _, record := range records {
		start, end, valid := undoMessageRange(sess.Conversation, record.messages)
		if !valid || (kept > 0 && start != previousEnd) {
			clear(records[:kept])
			kept = 0
		}
		if valid {
			records[kept] = record
			kept++
			previousEnd = end
		}
	}
	clear(records[kept:])
	sess.undoStack = records[:kept]
	limit := sessionWorkingMemoryBytes(c.cfg) / 4
	used := undoMemoryBytes(sess.undoStack) + undoMemoryBytes(sess.redoStack)
	for _, stack := range []*[]turnUndoRecord{&sess.undoStack, &sess.redoStack} {
		for limit > 0 && len(*stack) > 0 && used > limit {
			used -= undoMemoryBytes((*stack)[:1])
			(*stack)[0] = turnUndoRecord{}
			*stack = (*stack)[1:]
		}
	}
}

func undoTrees(undo, redo []turnUndoRecord) []string {
	trees := make([]string, 0, 2*(len(undo)+len(redo)))
	for _, records := range [][]turnUndoRecord{undo, redo} {
		for _, record := range records {
			trees = append(trees, record.beforeTree, record.afterTree)
		}
	}
	return trees
}

func (c *Controller) closeUndoStores() {
	c.mu.Lock()
	c.undoStoresClosed = true
	var stores []*shadowgit.Store
	for _, sess := range c.sessions {
		if sess == nil {
			continue
		}
		if sess.undoStore != nil {
			stores = append(stores, sess.undoStore)
		}
	}
	c.mu.Unlock()
	for _, store := range stores {
		_ = store.Close()
	}
}

// undoLastTurn reverts the current session's most recent turn: its
// conversation tail (the messages it appended) and the file changes it
// made. It refuses when the worktree has changes the turn did not make,
// since applying the file-side revert would silently discard them.
func (c *Controller) undoLastTurn() {
	c.mu.Lock()
	if len(c.sessions) == 0 || c.currentSession < 0 || c.currentSession >= len(c.sessions) {
		c.mu.Unlock()
		c.app.AddMessage("No active session.", "system")
		return
	}
	sess := c.sessions[c.currentSession]
	if sess == nil || sess.Conversation == nil {
		c.mu.Unlock()
		c.app.AddMessage("No active session.", "system")
		return
	}
	if sess.Streaming {
		c.mu.Unlock()
		c.app.AddMessage("A response is still running. Use /cancel before undoing.", "system")
		return
	}
	if len(sess.undoStack) == 0 {
		c.mu.Unlock()
		c.app.AddMessage("Nothing to undo.", "system")
		return
	}
	record := sess.undoStack[len(sess.undoStack)-1]
	store := sess.undoStore
	start, end, valid := undoMessageRange(sess.Conversation, record.messages)
	if !valid || end != len(sess.Conversation.Messages) {
		clear(sess.undoStack)
		sess.undoStack = nil
		trees := undoTrees(sess.undoStack, sess.redoStack)
		c.mu.Unlock()
		if store != nil {
			ctx, cancel := undoTimeoutContext()
			_ = store.RetainTrees(ctx, trees)
			cancel()
		}
		c.app.AddMessage("Undo history is outside the current working context.", "system")
		return
	}
	c.mu.Unlock()

	if store == nil {
		c.app.AddMessage("Undo is unavailable: this workspace is not a git repository.", "system")
		return
	}

	ctx, cancel := undoTimeoutContext()
	applyErr := store.Apply(ctx, record.afterTree, record.beforeTree)
	cancel()
	if applyErr != nil {
		if errors.Is(applyErr, shadowgit.ErrWorktreeChanged) {
			c.app.AddMessage("Worktree has changes this turn did not make; refusing to undo. Commit or stash them first.", "system")
		} else {
			c.app.AddMessage("Undo failed while restoring files: "+applyErr.Error(), "system")
		}
		return
	}

	// The restore ran without c.mu, so the session may have changed under
	// us. Re-validate the captured turn and every slice bound before
	// mutating the stacks or truncating the conversation.
	c.mu.Lock()
	if sess.Streaming || len(sess.undoStack) == 0 ||
		!sameTurnUndoRecord(sess.undoStack[len(sess.undoStack)-1], record) {
		c.mu.Unlock()
		c.app.AddMessage("Undo aborted: the session changed while restoring files; conversation was not changed.", "system")
		return
	}
	start, end, valid = undoMessageRange(sess.Conversation, record.messages)
	if !valid || end != len(sess.Conversation.Messages) ||
		start < 0 || start > len(sess.Conversation.Messages) {
		c.mu.Unlock()
		c.app.AddMessage("Undo aborted: the session changed while restoring files; conversation was not changed.", "system")
		return
	}
	sess.undoStack[len(sess.undoStack)-1] = turnUndoRecord{}
	sess.undoStack = sess.undoStack[:len(sess.undoStack)-1]
	sess.redoStack = append(sess.redoStack, record)
	sess.Conversation.Messages = sess.Conversation.Messages[:start]
	sess.Conversation.UpdateTokenCount()
	saveErr := (error)(nil)
	if c.store != nil {
		saveErr = sess.Conversation.SaveMessagesFrom(c.store, start)
	}

	messages := cloneMessages(sess.Conversation.Messages)
	c.mu.Unlock()
	c.rerenderTranscript(sess, messages)
	if saveErr != nil {
		c.app.AddMessage("Undid last turn, but failed to persist: "+saveErr.Error(), "system")
		return
	}
	c.app.AddMessage(fmt.Sprintf("Undid last turn (%d message(s), file changes reverted).", len(record.messages)), "system")
}

// redoLastTurn re-applies the most recently undone turn.
func (c *Controller) redoLastTurn() {
	c.mu.Lock()
	if len(c.sessions) == 0 || c.currentSession < 0 || c.currentSession >= len(c.sessions) {
		c.mu.Unlock()
		c.app.AddMessage("No active session.", "system")
		return
	}
	sess := c.sessions[c.currentSession]
	if sess == nil || sess.Conversation == nil {
		c.mu.Unlock()
		c.app.AddMessage("No active session.", "system")
		return
	}
	if sess.Streaming {
		c.mu.Unlock()
		c.app.AddMessage("A response is still running. Use /cancel before redoing.", "system")
		return
	}
	if len(sess.redoStack) == 0 {
		c.mu.Unlock()
		c.app.AddMessage("Nothing to redo.", "system")
		return
	}
	record := sess.redoStack[len(sess.redoStack)-1]
	store := sess.undoStore
	c.mu.Unlock()

	if store == nil {
		c.app.AddMessage("Redo is unavailable: this workspace is not a git repository.", "system")
		return
	}

	ctx, cancel := undoTimeoutContext()
	applyErr := store.Apply(ctx, record.beforeTree, record.afterTree)
	cancel()
	if applyErr != nil {
		if errors.Is(applyErr, shadowgit.ErrWorktreeChanged) {
			c.app.AddMessage("Worktree has changes since the undo; refusing to redo. Commit or stash them first.", "system")
		} else {
			c.app.AddMessage("Redo failed while restoring files: "+applyErr.Error(), "system")
		}
		return
	}

	// The restore ran without c.mu, so the session may have changed under
	// us. Re-validate the captured turn and stack bounds before popping
	// the redo stack or appending its messages.
	c.mu.Lock()
	if sess.Streaming || len(sess.redoStack) == 0 ||
		!sameTurnUndoRecord(sess.redoStack[len(sess.redoStack)-1], record) {
		c.mu.Unlock()
		c.app.AddMessage("Redo aborted: the session changed while restoring files; conversation was not changed.", "system")
		return
	}
	sess.redoStack[len(sess.redoStack)-1] = turnUndoRecord{}
	sess.redoStack = sess.redoStack[:len(sess.redoStack)-1]
	sess.undoStack = append(sess.undoStack, record)
	messagesBefore := len(sess.Conversation.Messages)
	sess.Conversation.Messages = append(sess.Conversation.Messages, record.messages...)
	sess.Conversation.UpdateTokenCount()
	saveErr := (error)(nil)
	if c.store != nil {
		saveErr = sess.Conversation.SaveMessagesFrom(c.store, messagesBefore)
	}
	retainedBefore := len(sess.undoStack) + len(sess.redoStack)
	boundErr := c.boundSessionWorkingSetLocked(sess)
	if boundErr != nil {
		sess.persistenceErr = boundErr
	}
	var trees []string
	if len(sess.undoStack)+len(sess.redoStack) < retainedBefore {
		trees = undoTrees(sess.undoStack, sess.redoStack)
	}
	messages := cloneMessages(sess.Conversation.Messages)
	c.mu.Unlock()

	if trees != nil {
		ctx, cancel := undoTimeoutContext()
		_ = store.RetainTrees(ctx, trees)
		cancel()
	}

	c.rerenderTranscript(sess, messages)
	if saveErr != nil {
		c.app.AddMessage("Redid last turn, but failed to persist: "+saveErr.Error(), "system")
		return
	}
	if boundErr != nil {
		c.app.SetStatus("Paused - session memory budget")
		c.app.AddMessage("Redid last turn; working context paused: "+boundErr.Error(), "system")
		return
	}
	c.app.AddMessage(fmt.Sprintf("Redid last turn (%d message(s), file changes restored).", len(record.messages)), "system")
}

// rerenderTranscript rebuilds the current session while reusing its bounded
// syntax parser cache.
func (c *Controller) rerenderTranscript(sess *SessionState, messages []conversation.Message) {
	c.app.clearScrollback(true)
	c.app.WelcomeScreen()
	c.app.addMessageImmediately("Session: "+sess.ID, "system")
	renderConversationHistoryImmediately(c.app, messages)
	c.app.bindPresentationSession(sess.ID)
}

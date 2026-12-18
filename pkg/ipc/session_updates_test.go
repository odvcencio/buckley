package ipc

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"

	"m31labs.dev/buckley/pkg/ipc/gosxui"
	ipcpb "m31labs.dev/buckley/pkg/ipc/proto"
	"m31labs.dev/buckley/pkg/storage"
	"m31labs.dev/buckley/pkg/ui/viewmodel"
)

func newSessionUpdateStore(t *testing.T) *storage.Store {
	t.Helper()
	store, err := storage.New(filepath.Join(t.TempDir(), "sessions.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	now := time.Now()
	if err := store.CreateSession(&storage.Session{ID: "s", Principal: "alice", CreatedAt: now, LastActive: now}); err != nil {
		t.Fatal(err)
	}
	return store
}

type sessionUpdateFeed chan Event

func (feed sessionUpdateFeed) BroadcastEvent(e Event) { feed <- e }

func TestStorageEvents_OneSnapshotPerBatchAndOverflowRecovery(t *testing.T) {
	for _, n := range []int{100, 400} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			store := newSessionUpdateStore(t)
			s := &Server{hub: NewHub(), viewAssembler: viewmodel.NewAssembler(store, nil, nil)}
			feed := make(sessionUpdateFeed, 2*n+10)
			s.hub.AddForwarder(feed)
			t.Cleanup(s.waitForViewPatches)
			release := make(chan struct{})
			store.AddObserverWithResync(storage.ObserverFunc(func(e storage.Event) { <-release; s.onStorageEvent(e) }), s.resyncSessionView)
			messages := make([]*storage.Message, n)
			for i := range messages {
				messages[i] = &storage.Message{SessionID: "s", Role: "user", Content: "message", Tokens: 1}
			}
			err := store.SaveMessagesBatch(messages)
			close(release)
			if err != nil {
				t.Fatal(err)
			}
			if n == 400 && store.DroppedObserverEvents() == 0 {
				t.Fatal("test did not force overflow")
			}
			deadline := time.After(5 * time.Second)
			messagesSeen, updates := 0, 0
			for {
				select {
				case event := <-feed:
					switch event.Type {
					case "message.created":
						messagesSeen++
					case "session.updated":
						updates++
					case "view.patch":
						patch := event.Payload.(viewmodel.Patch)
						if patch.Session.Metrics.TotalTokens != n {
							t.Fatalf("stale patch %+v", patch.Session.Metrics)
						}
						if n == 100 && (messagesSeen != 100 || updates != 1) {
							t.Fatalf("premature patch after %d messages and %d updates", messagesSeen, updates)
						}
						return
					}
				case <-deadline:
					t.Fatal("no converged view")
				}
			}
		})
	}
}

func TestReplaySessionEvents_FiltersPagesAndStopsAtOriginalHighWater(t *testing.T) {
	store := newSessionUpdateStore(t)
	save := func(i int, kind string) {
		t.Helper()
		if err := store.SaveIPCEvent(storage.IPCEvent{SessionID: "s", ID: fmt.Sprintf("%04d", i), Type: kind, Payload: []byte(`{"n":1}`)}); err != nil {
			t.Fatal(err)
		}
	}
	for i := 1; i <= 135; i++ {
		kind := "unmatched"
		if i == 1 || i == 135 {
			kind = "tool.started"
		} else if i == 66 {
			kind = "mission.created"
		}
		save(i, kind)
	}
	s := NewGRPCService(&Server{store: store})
	t.Cleanup(s.Close)
	s.cacheSessionOwner("s", "alice")
	sub := &eventSubscriber{principal: "alice", filter: &ipcpb.SubscribeRequest{SessionId: "s", LastEventId: "0000", EventTypes: []string{"tool.*", "mission.*"}}}
	var got []string
	through, err := s.replaySessionEvents(t.Context(), sub, func(event *ipcpb.Event) error {
		if len(got) == 0 {
			save(136, "tool.started")
		}
		got = append(got, event.EventId)
		return nil
	})
	if err != nil || through != "0135" || !reflect.DeepEqual(got, []string{"0001", "0135"}) {
		t.Fatalf("replay %v through %q, err %v", got, through, err)
	}
}

func TestStructValueToMap_ConcurrentTags(t *testing.T) {
	type payload struct {
		ID       string `json:"id"`
		Optional string `json:",omitempty"`
		Hidden   string `json:"-"`
		private  string
	}
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			value := payload{ID: "x", Hidden: "hidden", private: "private"}
			if i%2 == 0 {
				value.Optional = "ok"
			}
			got, ok := structValueToMap(reflect.ValueOf(&value))
			if !ok || got["id"] != "x" || len(got) != 2-i%2 || (i%2 == 0 && got["Optional"] != "ok") {
				t.Errorf("fields %v", got)
			}
		}()
	}
	wg.Wait()
}

type refreshReviewCounter struct{ reads int }

func (p *refreshReviewCounter) ListRecentReviews(context.Context, int) ([]gosxui.ReviewView, error) {
	p.reads++
	return []gosxui.ReviewView{{ID: "r"}}, nil
}
func (p *refreshReviewCounter) ReviewStats(context.Context) (gosxui.ReviewStatsView, error) {
	p.reads++
	return gosxui.ReviewStatsView{}, nil
}

func TestGoSXBackend_RefreshReadsOnlyActivePanels(t *testing.T) {
	store := newSessionUpdateStore(t)
	if err := store.SaveMessage(&storage.Message{SessionID: "s", Role: "user", Content: "hello", Timestamp: time.Now()}); err != nil {
		t.Fatal(err)
	}
	reviews := &refreshReviewCounter{}
	backend := gosxBackend{server: &Server{store: store}, reviewHistory: reviews}
	load := func(url string) gosxui.PageData {
		req := httptest.NewRequest(http.MethodGet, url, nil)
		req.Header.Set("X-Buckley-Partial", "1")
		req = req.WithContext(context.WithValue(req.Context(), principalContextKey, &requestPrincipal{Name: "alice", Scope: storage.TokenScopeMember}))
		data, err := backend.Load(req.Context(), req)
		if err != nil || data.Error != "" {
			t.Fatalf("refresh %s, err %v", data.Error, err)
		}
		return data
	}
	if data := load("/?session=s"); reviews.reads != 0 || len(data.Messages) != 1 {
		t.Fatalf("session refresh reads=%d messages=%d", reviews.reads, len(data.Messages))
	}
	if data := load("/?session=s&view=reviews"); reviews.reads != 2 || len(data.Messages) != 0 || len(data.Reviews) != 1 {
		t.Fatalf("review refresh reads=%d messages=%d", reviews.reads, len(data.Messages))
	}
}

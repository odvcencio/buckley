package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"net/netip"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"
)

const maxTailnetStdout = 32 << 20

var tailnetCGNAT = netip.MustParsePrefix("100.64.0.0/10")

var (
	tailnetUserRe = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
	tailnetHostRe = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?(?:\.[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?)*$`)
	tailnetDirRe  = regexp.MustCompile(`^/[A-Za-z0-9._/-]+$`)
	tailnetHeadRe = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)
)

func validTailnetUser(user string) bool {
	return len(user) >= 1 && len(user) <= 32 && user[0] != '.' && user[0] != '-' && user[len(user)-1] != '.' && tailnetUserRe.MatchString(user)
}

func validTailnetHost(host string) bool {
	if len(host) == 0 || len(host) > 253 {
		return false
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		return addr.Is4()
	}
	return tailnetHostRe.MatchString(host)
}

func validTailnetDir(dir string) bool {
	if len(dir) < 2 || dir[len(dir)-1] == '/' || !tailnetDirRe.MatchString(dir) {
		return false
	}
	for _, seg := range strings.Split(dir[1:], "/") {
		if seg == "" || seg == "." || seg == ".." {
			return false
		}
	}
	return true
}

func parseTailnetPeer(peer string) (string, string, string, error) {
	idx := strings.Index(peer, ":/")
	if idx < 0 {
		return "", "", "", fmt.Errorf("invalid tailnet peer %q: expected [user@]host:/absolute/path", peer)
	}
	target := peer[:idx]
	dir := peer[idx+1:]
	user := ""
	host := target
	if at := strings.LastIndex(target, "@"); at >= 0 {
		user = target[:at]
		host = target[at+1:]
		if !validTailnetUser(user) {
			return "", "", "", fmt.Errorf("invalid tailnet peer %q: invalid user", peer)
		}
	}
	if !validTailnetHost(host) {
		return "", "", "", fmt.Errorf("invalid tailnet peer %q: invalid host", peer)
	}
	if !validTailnetDir(dir) {
		return "", "", "", fmt.Errorf("invalid tailnet peer %q: invalid directory", peer)
	}
	return user, host, dir, nil
}

func extractDeclaredHostPeers(params map[string]any) []string {
	if params == nil {
		return nil
	}
	var out []string
	seen := make(map[string]struct{})
	add := func(raw string) {
		h := strings.TrimSpace(raw)
		if h == "" || h == "local" || h == "auto" {
			return
		}
		target := ""
		switch {
		case strings.HasPrefix(h, "peer:"):
			target = strings.TrimSpace(strings.TrimPrefix(h, "peer:"))
		case strings.HasPrefix(h, "remote:"):
			name := strings.TrimSpace(strings.TrimPrefix(h, "remote:"))
			for _, entry := range strings.Split(os.Getenv("BUCKLEY_SWARM_PEERS"), ",") {
				entry = strings.TrimSpace(entry)
				if entry == "" {
					continue
				}
				if strings.Contains(entry, name) {
					target = entry
					break
				}
			}
		}
		if target == "" {
			return
		}
		if _, ok := seen[target]; ok {
			return
		}
		seen[target] = struct{}{}
		out = append(out, target)
	}
	if topHost, ok := params["host"].(string); ok {
		add(topHost)
	}
	if rawWorkers, ok := params["workers"].([]any); ok {
		for _, raw := range rawWorkers {
			if wm, ok := raw.(map[string]any); ok {
				if wh, ok := wm["host"].(string); ok {
					add(wh)
				}
			}
		}
	}
	return out
}

func validTailnetHead(head string) bool {
	return tailnetHeadRe.MatchString(head)
}

func resolveTailnetHost(ctx context.Context, host string) (netip.Addr, error) {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "tailscale", "ip", "-4", host)
	cmd.Stderr = io.Discard
	cmd.WaitDelay = 2 * time.Second
	var buf bytes.Buffer
	cmd.Stdout = &buf
	if err := cmd.Run(); err != nil {
		return netip.Addr{}, fmt.Errorf("resolve tailnet host %q via tailscale: %w", host, err)
	}
	text := strings.TrimSpace(buf.String())
	addr, err := netip.ParseAddr(text)
	if err != nil || !addr.Is4() {
		return netip.Addr{}, fmt.Errorf("resolve tailnet host %q: tailscale did not return an IPv4 address", host)
	}
	if !tailnetCGNAT.Contains(addr) {
		return netip.Addr{}, fmt.Errorf("resolve tailnet host %q: address %s is outside 100.64.0.0/10", host, addr.String())
	}
	return addr, nil
}

func tailnetStreamSender(head string, writes, stream bool) func(context.Context, string, []byte) ([]byte, error) {
	return func(ctx context.Context, peer string, payload []byte) ([]byte, error) {
		if !validTailnetHead(head) {
			return nil, fmt.Errorf("invalid head %q: expected 40 or 64 lowercase hex characters", head)
		}
		user, host, dir, err := parseTailnetPeer(peer)
		if err != nil {
			return nil, err
		}
		addr, err := resolveTailnetHost(ctx, host)
		if err != nil {
			return nil, err
		}
		dest := addr.String()
		if user != "" {
			dest = user + "@" + dest
		}
		remote := fmt.Sprintf(`cd '%s' && { test "$(git rev-parse HEAD)" = '%s' && git diff --quiet HEAD -- && buckley trust status | grep -Fxq 'Status:  trusted'; } </dev/null && exec buckley agent swarm --file -`, dir, head)
		if writes {
			remote += " --receive-writes=" + head
		}
		streamID := ""
		if stream {
			var idBytes [16]byte
			if _, err := rand.Read(idBytes[:]); err != nil {
				return nil, fmt.Errorf("tailnet ssh to %s: generate stream id: %w", dest, err)
			}
			streamID = hex.EncodeToString(idBytes[:])
			fmt.Fprintf(os.Stderr, "tailnet swarm peer=%s id=%s\n", peer, streamID)
			remote += " --record-swarm=" + streamID
		}
		cmd := exec.CommandContext(ctx, "ssh", "-F", "/dev/null", "-T", "-o", "BatchMode=yes", "-o", "StrictHostKeyChecking=yes", "-o", "ConnectTimeout=10", "-o", "ForwardAgent=no", "-o", "ClearAllForwardings=yes", dest, remote)
		cmd.Stdin = bytes.NewReader(payload)
		cmd.Stderr = io.Discard
		cmd.WaitDelay = 2 * time.Second
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			return nil, fmt.Errorf("tailnet ssh to %s: %w", dest, err)
		}
		if err := cmd.Start(); err != nil {
			return nil, fmt.Errorf("tailnet ssh to %s: %w", dest, err)
		}
		var out []byte
		var readErr error
		if stream {
			out, readErr = readSwarmStream(stdout, streamID, func(idx int) {
				fmt.Fprintf(os.Stderr, "tailnet swarm peer=%s id=%s worker=%d received\n", peer, streamID, idx)
			})
			if readErr != nil {
				_ = stdout.Close()
				_ = cmd.Process.Kill()
				_ = cmd.Wait()
				if ctx.Err() != nil {
					return out, fmt.Errorf("tailnet ssh to %s: %w", dest, ctx.Err())
				}
				return out, fmt.Errorf("tailnet ssh to %s: read stdout: %w", dest, readErr)
			}
		} else {
			out, readErr = io.ReadAll(io.LimitReader(stdout, maxTailnetStdout+1))
			if len(out) > maxTailnetStdout {
				_ = stdout.Close()
				if cmd.Process != nil {
					_ = cmd.Process.Kill()
				}
				_ = cmd.Wait()
				return nil, fmt.Errorf("tailnet ssh to %s: stdout exceeds %d bytes", dest, maxTailnetStdout)
			}
		}
		waitErr := cmd.Wait()
		if readErr != nil {
			return out, fmt.Errorf("tailnet ssh to %s: read stdout: %w", dest, readErr)
		}
		if ctx.Err() != nil {
			return out, fmt.Errorf("tailnet ssh to %s: %w", dest, ctx.Err())
		}
		if waitErr != nil {
			return out, fmt.Errorf("tailnet ssh to %s: remote command failed (preflight or agent swarm): %w", dest, waitErr)
		}
		return out, nil
	}
}

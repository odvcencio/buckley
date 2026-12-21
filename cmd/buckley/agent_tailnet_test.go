package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseTailnetPeer(t *testing.T) {
	tests := []struct {
		name, peer, user, host, dir string
		wantErr                     bool
	}{
		{"valid", "alice@bob:/abs/repo", "alice", "bob", "/abs/repo", false},
		{"valid caps host", "alice@Bob-1.tailnet:/a_b", "alice", "Bob-1.tailnet", "/a_b", false},
		{"relative", "alice@bob:repo", "", "", "", true},
		{"empty path", "alice@bob:", "", "", "", true},
		{"no colon", "alice@bob/abs", "", "", "", true},
		{"semicolon host", "alice@bob;rm:/abs", "", "", "", true},
		{"dollar host", "alice@bob$(id):/abs", "", "", "", true},
		{"backtick host", "alice@bob`id`:/abs", "", "", "", true},
		{"pipe host", "alice@bob|id:/abs", "", "", "", true},
		{"space host", "alice@bo b:/abs", "", "", "", true},
		{"dash host option", "alice@-oProxyCommand=id:/abs", "", "", "", true},
		{"dash user option", "-oProxyCommand=id@bob:/abs", "", "", "", true},
		{"slash host", "alice@bo/b:/abs", "", "", "", true},
		{"empty host", "alice@:/abs", "", "", "", true},
		{"empty user", "@bob:/abs", "", "", "", true},
		{"newline path", "alice@bob:/abs\nrm", "", "", "", true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			u, h, d, err := parseTailnetPeer(tc.peer)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("parseTailnetPeer(%q) = %q,%q,%q want error", tc.peer, u, h, d)
				}
				return
			}
			if err != nil || u != tc.user || h != tc.host || d != tc.dir {
				t.Fatalf("parseTailnetPeer(%q) = %q,%q,%q,%v want %q,%q,%q", tc.peer, u, h, d, err, tc.user, tc.host, tc.dir)
			}
		})
	}
}

func writeTailnetStub(t *testing.T, dir, name, body string) {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
}

func setupTailnetStubs(t *testing.T, payload []byte) (peer, capture string) {
	t.Helper()
	bin := t.TempDir()
	repo := t.TempDir()
	capture = filepath.Join(t.TempDir(), "sshargs")
	writeTailnetStub(t, bin, "tailscale", "#!/bin/sh\nif [ \"$#\" -ne 3 ] || [ \"$1\" != ip ] || [ \"$2\" != -4 ] || [ \"$3\" != bob ]; then exit 9; fi\nprintf '%s\\n' \"${TEST_TAILSCALE_IP:-100.70.1.2}\"\n")
	writeTailnetStub(t, bin, "git", "#!/bin/sh\ncase \"$*\" in\n *rev-parse*HEAD*) printf '%s\\n' \"$TEST_HEAD\" ;;\n *diff*--quiet*) exit 0 ;;\n *) echo \"unexpected git $*\" >&2; exit 9 ;;\nesac\n")
	writeTailnetStub(t, bin, "buckley", "#!/bin/sh\nif [ \"$1\" = trust ]; then printf 'Status:  %s\\n' \"$TEST_TRUST\"; exit 0; fi\nif [ \"$1\" = agent ] && [ \"$2\" = swarm ]; then [ \"$(pwd)\" = \"$TEST_EXPECT_DIR\" ] || { echo \"bad cwd $(pwd)\" >&2; exit 8; }; exec cat; fi\necho \"unexpected buckley $*\" >&2; exit 9\n")
	writeTailnetStub(t, bin, "ssh", "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$SSH_CAPTURE\"\nfor a in \"$@\"; do case \"$a\" in *BatchMode=yes*) : ;; *StrictHostKeyChecking=*) : ;; *\"$TEST_PAYLOAD\"*) echo payload-in-args >&2; exit 7 ;; esac; done\ncase \" $* \" in *BatchMode=yes*) ;; *) echo no-batchmode >&2; exit 7;; esac\ncase \" $* \" in *StrictHostKeyChecking=*) ;; *) echo no-strict >&2; exit 7;; esac\nfor last; do :; done\nexec /bin/sh -c \"$last\"\n")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("SSH_CAPTURE", capture)
	t.Setenv("TEST_EXPECT_DIR", repo)
	t.Setenv("TEST_PAYLOAD", string(payload))
	return "alice@bob:" + repo, capture
}

func TestTailnetSender_RoundtripAndFailures(t *testing.T) {
	head := strings.Repeat("a", 40)
	payload := []byte("exact payload\nsecond line\n")
	tests := []struct {
		name, testHead, trust, ip string
		wantErr                   bool
	}{
		{"success", head, "trusted", "100.70.1.2", false},
		{"wrong head", strings.Repeat("b", 40), "trusted", "100.70.1.2", true},
		{"restricted trust", head, "restricted", "100.70.1.2", true},
		{"non-tailnet ip", head, "trusted", "192.168.1.5", true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			peer, capture := setupTailnetStubs(t, payload)
			t.Setenv("TEST_HEAD", tc.testHead)
			t.Setenv("TEST_TRUST", tc.trust)
			t.Setenv("TEST_TAILSCALE_IP", tc.ip)
			out, err := tailnetStreamSender(head, false, false)(t.Context(), peer, payload)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("want error, got out %q", out)
				}
				if tc.ip != "100.70.1.2" {
					if _, serr := os.Stat(capture); serr == nil {
						t.Fatal("ssh should not run for non-tailnet ip")
					}
				}
				return
			}
			if err != nil {
				t.Fatalf("sender: %v", err)
			}
			if !bytes.Equal(out, payload) {
				t.Fatalf("out = %q want %q", out, payload)
			}
			b, err := os.ReadFile(capture)
			if err != nil {
				t.Fatal(err)
			}
			args := strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
			joined := strings.Join(args, " ")
			for _, want := range []string{"BatchMode=yes", "StrictHostKeyChecking=yes", "alice@100.70.1.2"} {
				if !strings.Contains(joined, want) {
					t.Fatalf("ssh args %q missing %q", joined, want)
				}
			}
			for _, a := range args {
				if a == string(payload) || strings.Contains(a, "exact payload") {
					t.Fatalf("payload leaked in ssh arg %q", a)
				}
			}
		})
	}
}

func TestExtractDeclaredHostPeers(t *testing.T) {
	t.Setenv("BUCKLEY_SWARM_PEERS", "alice@gpu-1:/srv/repo,bob@gpu-2:/srv/repo")
	params := map[string]any{
		"host": "local",
		"workers": []any{
			map[string]any{"id": "w1", "host": "auto"},
			map[string]any{"id": "w2", "host": "peer:carol@box:/repo"},
			map[string]any{"id": "w3", "host": "remote:gpu-2"},
			map[string]any{"id": "w4", "host": "peer:carol@box:/repo"},
		},
	}
	got := extractDeclaredHostPeers(params)
	if len(got) != 2 || got[0] != "carol@box:/repo" || got[1] != "bob@gpu-2:/srv/repo" {
		t.Fatalf("extractDeclaredHostPeers = %v, want [carol@box:/repo bob@gpu-2:/srv/repo]", got)
	}
}

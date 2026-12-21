package builtin

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

func TestEusociaTool_NameAndSchema(t *testing.T) {
	tool := &EusociaTool{}
	if got := tool.Name(); got != "eusocia" {
		t.Fatalf("Name() = %q, want eusocia", got)
	}
	schema := tool.Parameters()
	if schema.Type != "object" {
		t.Fatalf("schema.Type = %q, want object", schema.Type)
	}
	if !reflect.DeepEqual(schema.Required, []string{"action"}) {
		t.Fatalf("schema.Required = %v, want [action]", schema.Required)
	}
	if !reflect.DeepEqual(schema.Properties["action"].Enum, eusociaActions) {
		t.Fatalf("action enum = %v, want %v", schema.Properties["action"].Enum, eusociaActions)
	}
}

func TestEusociaTool_Check(t *testing.T) {
	workDir := t.TempDir()
	validEUS := `
swarm "demo" {
  initial_task = "verify check"
  worker "w1" {
    role = "implementer"
    resources = ["pkg/a.go"]
  }
}
`
	if err := os.WriteFile(filepath.Join(workDir, "valid.eus"), []byte(validEUS), 0o644); err != nil {
		t.Fatal(err)
	}
	conflictEUS := `
swarm "conflict" {
  initial_task = "overlap check"
  worker "w1" {
    role = "implementer"
    resources = ["pkg/a.go"]
  }
  worker "w2" {
    role = "implementer"
    resources = ["pkg/a.go"]
  }
}
`
	if err := os.WriteFile(filepath.Join(workDir, "conflict.eus"), []byte(conflictEUS), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workDir, "invalid.eus"), []byte(`swarm "broken" { = }`), 0o644); err != nil {
		t.Fatal(err)
	}

	tool := &EusociaTool{}
	tool.SetWorkDir(workDir)

	t.Run("valid file", func(t *testing.T) {
		res, err := tool.Execute(map[string]any{"action": "check", "path": "valid.eus"})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !res.Success {
			t.Fatalf("expected success, got error=%q data=%#v", res.Error, res.Data)
		}
		if valid, _ := res.Data["valid"].(bool); !valid {
			t.Fatalf("valid = %v, want true", res.Data["valid"])
		}
		if hasSwarm, _ := res.Data["has_swarm"].(bool); !hasSwarm {
			t.Fatalf("has_swarm = %v, want true", res.Data["has_swarm"])
		}
		if wc, _ := res.Data["worker_count"].(int); wc != 1 {
			t.Fatalf("worker_count = %v, want 1", res.Data["worker_count"])
		}
	})

	t.Run("template check", func(t *testing.T) {
		pkgDir := filepath.Join(workDir, "pkg")
		if err := os.MkdirAll(pkgDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(pkgDir, "a.go"), []byte("package pkg\nfunc F() {}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		res, err := tool.Execute(map[string]any{
			"action": "check",
			"path":   "@plan-wave",
			"params": map[string]any{"target_dir": "pkg"},
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !res.Success {
			t.Fatalf("expected @plan-wave check to succeed, got %q", res.Error)
		}
	})

	t.Run("claim conflict fails", func(t *testing.T) {
		res, err := tool.Execute(map[string]any{"action": "check", "path": "conflict.eus"})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res.Success {
			t.Fatalf("expected claim conflict check to fail, got data=%#v", res.Data)
		}
		if valid, _ := res.Data["valid"].(bool); valid {
			t.Fatalf("valid = true, want false")
		}
	})

	t.Run("syntax error fails with diagnostics", func(t *testing.T) {
		res, err := tool.Execute(map[string]any{"action": "check", "path": "invalid.eus"})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res.Success || strings.TrimSpace(res.Error) == "" {
			t.Fatalf("expected syntax failure with diagnostics, got res=%#v", res)
		}
	})

	t.Run("path traversal rejected", func(t *testing.T) {
		res, err := tool.Execute(map[string]any{"action": "check", "path": "../outside.eus"})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res.Success {
			t.Fatal("expected traversal path to fail")
		}
	})
}

func TestEusociaTool_Templates(t *testing.T) {
	tool := &EusociaTool{}

	res, err := tool.Execute(map[string]any{"action": "templates"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !res.Success {
		t.Fatalf("templates list failed: %s", res.Error)
	}
	count, _ := res.Data["count"].(int)
	if count == 0 {
		t.Fatal("expected at least one embedded template")
	}

	single, err := tool.Execute(map[string]any{"action": "templates", "template": "plan-wave"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !single.Success {
		t.Fatalf("templates single failed: %s", single.Error)
	}
	src, _ := single.Data["source"].(string)
	if !strings.Contains(src, "swarm") {
		t.Fatalf("expected .eus source in template lookup, got %q", src)
	}

	missing, err := tool.Execute(map[string]any{"action": "templates", "template": "does-not-exist"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if missing.Success {
		t.Fatal("expected missing template lookup to fail")
	}
}

func TestEusociaTool_SubprocessArgsAndValidation(t *testing.T) {
	workDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(workDir, "pipe.eus"), []byte(`swarm "s" { initial_task = "ok" }`), 0o644); err != nil {
		t.Fatal(err)
	}

	orig := eusociaRunCLI
	t.Cleanup(func() { eusociaRunCLI = orig })

	var captured buckleyCLIRunOptions
	eusociaRunCLI = func(_ context.Context, opts buckleyCLIRunOptions) (*Result, error) {
		captured = opts
		return &Result{Success: true, Data: map[string]any{"args": opts.Args}}, nil
	}

	tool := &EusociaTool{}
	tool.SetWorkDir(workDir)

	cases := []struct {
		name      string
		params    map[string]any
		wantArgs  []string
		wantJSON  bool
		wantError bool
	}{
		{
			name:   "explain file with params",
			params: map[string]any{"action": "explain", "path": "pipe.eus", "allow_sunset": true, "params": map[string]any{"limit": 3, "mode": "fast"}},
			wantArgs: []string{
				"eusocia", "explain", "--dir=" + workDir, "--allow-sunset", "--param=limit=3", "--param=mode=fast", "--format=json", "pipe.eus",
			},
			wantJSON: true,
		},
		{
			name:   "run template",
			params: map[string]any{"action": "run", "path": "@plan-wave", "pipeline": "wave1"},
			wantArgs: []string{
				"eusocia", "run", "--dir=" + workDir, "--pipeline=wave1", "--format=json", "@plan-wave",
			},
			wantJSON: true,
		},
		{
			name:   "resume",
			params: map[string]any{"action": "resume", "run_id": "run-123", "path": "pipe.eus"},
			wantArgs: []string{
				"eusocia", "resume", "--dir=" + workDir, "--format=json", "run-123", "pipe.eus",
			},
			wantJSON: true,
		},
		{
			name:   "status with events",
			params: map[string]any{"action": "status", "run_id": "run-123", "events": true},
			wantArgs: []string{
				"eusocia", "status", "--dir=" + workDir, "--events", "--format=json", "run-123",
			},
			wantJSON: true,
		},
		{
			name:   "pause",
			params: map[string]any{"action": "pause", "run_id": "run-123", "reason": "review"},
			wantArgs: []string{
				"eusocia", "pause", "--dir=" + workDir, "--reason=review", "--format=json", "run-123",
			},
			wantJSON: true,
		},
		{
			name:   "stop",
			params: map[string]any{"action": "stop", "run_id": "run-123", "reason": "abort"},
			wantArgs: []string{
				"eusocia", "stop", "--dir=" + workDir, "--reason=abort", "--format=json", "run-123",
			},
			wantJSON: true,
		},
		{
			name:   "runs filtered",
			params: map[string]any{"action": "runs", "status": "waiting", "pipeline": "wave1"},
			wantArgs: []string{
				"eusocia", "runs", "--dir=" + workDir, "--status=waiting", "--pipeline=wave1", "--format=json",
			},
			wantJSON: true,
		},
		{
			name:   "history",
			params: map[string]any{"action": "history", "pipeline": "wave1"},
			wantArgs: []string{
				"eusocia", "history", "--dir=" + workDir, "--pipeline=wave1", "--format=json",
			},
			wantJSON: true,
		},
		{
			name:   "sunset",
			params: map[string]any{"action": "sunset", "path": "pipe.eus", "reason": "superseded", "replaced_by": "pipe.eus"},
			wantArgs: []string{
				"eusocia", "sunset", "--dir=" + workDir, "--reason=superseded", "--replaced-by=pipe.eus", "pipe.eus",
			},
			wantJSON: false,
		},
		{name: "missing action", params: map[string]any{}, wantError: true},
		{name: "unknown action", params: map[string]any{"action": "bogus"}, wantError: true},
		{name: "status missing run_id", params: map[string]any{"action": "status"}, wantError: true},
		{name: "pause flag run_id", params: map[string]any{"action": "pause", "run_id": "--evil"}, wantError: true},
		{name: "run traversal path", params: map[string]any{"action": "run", "path": "../escape.eus"}, wantError: true},
		{name: "sunset missing reason", params: map[string]any{"action": "sunset", "path": "pipe.eus"}, wantError: true},
		{name: "runs invalid status", params: map[string]any{"action": "runs", "status": "bogus"}, wantError: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			captured = buckleyCLIRunOptions{}
			res, err := tool.Execute(tc.params)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if tc.wantError {
				if res.Success {
					t.Fatalf("expected failure, got res=%#v", res)
				}
				return
			}
			if !res.Success {
				t.Fatalf("expected success, got error=%q", res.Error)
			}
			if !reflect.DeepEqual(captured.Args, tc.wantArgs) {
				t.Fatalf("args = %v, want %v", captured.Args, tc.wantArgs)
			}
			if captured.ParseJSON != tc.wantJSON {
				t.Fatalf("ParseJSON = %v, want %v", captured.ParseJSON, tc.wantJSON)
			}
		})
	}
}

func TestEusociaTool_Plan(t *testing.T) {
	workDir := t.TempDir()
	pkgDir := filepath.Join(workDir, "pkg")
	if err := os.MkdirAll(pkgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pkgDir, "a.go"), []byte("package pkg\n\nfunc A() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	tool := &EusociaTool{}
	tool.SetWorkDir(workDir)
	planParams := map[string]any{
		"action":  "plan",
		"targets": []string{"pkg/a.go"},
		"goal":    "Improve package behavior",
	}

	t.Run("in memory", func(t *testing.T) {
		res, err := tool.Execute(planParams)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !res.Success {
			t.Fatalf("plan failed: %s", res.Error)
		}
		if eus, _ := res.Data["eus"].(string); eus == "" {
			t.Fatal("expected generated Eusocia source")
		}
		if _, ok := res.Data["workers"].(int); !ok {
			t.Fatalf("workers has unexpected type: %T", res.Data["workers"])
		}
		if _, ok := res.Data["waves"]; !ok {
			t.Fatal("expected waves in result")
		}
	})

	t.Run("plan controls", func(t *testing.T) {
		params := map[string]any{}
		for key, value := range planParams {
			params[key] = value
		}
		params["calibrate"] = false
		params["promote_incremental"] = true
		params["verify_timeout_seconds"] = 37.5
		res, err := tool.Execute(params)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !res.Success {
			t.Fatalf("plan failed: %s", res.Error)
		}
		eus, _ := res.Data["eus"].(string)
		if !strings.Contains(eus, "promote_incremental = true") {
			t.Fatalf("generated plan does not enable incremental promotion:\\n%s", eus)
		}
		if !strings.Contains(eus, "verify_timeout_seconds = 37.5") {
			t.Fatalf("generated plan does not include verification timeout:\\n%s", eus)
		}
		if calibrated, ok := res.Data["calibrated"].(bool); !ok || calibrated {
			t.Fatalf("calibrated = %v, want false", res.Data["calibrated"])
		}
	})

	t.Run("reject negative verification timeout", func(t *testing.T) {
		params := map[string]any{}
		for key, value := range planParams {
			params[key] = value
		}
		params["verify_timeout_seconds"] = -1
		res, err := tool.Execute(params)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res.Success || !strings.Contains(res.Error, "verify_timeout_seconds") {
			t.Fatalf("expected invalid timeout failure, got %#v", res)
		}
	})

	t.Run("write_to", func(t *testing.T) {
		params := map[string]any{}
		for key, value := range planParams {
			params[key] = value
		}
		params["write_to"] = "generated/nested/plan.eus"
		res, err := tool.Execute(params)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !res.Success {
			t.Fatalf("plan failed: %s", res.Error)
		}
		writtenPath := filepath.Join(workDir, "generated", "nested", "plan.eus")
		written, err := os.ReadFile(writtenPath)
		if err != nil {
			t.Fatal(err)
		}
		if string(written) != res.Data["eus"].(string) {
			t.Fatal("written plan differs from returned Eusocia source")
		}
		if got := res.Data["path"]; got != "generated/nested/plan.eus" {
			t.Fatalf("path = %v, want workspace-relative write_to", got)
		}
		info, err := os.Stat(writtenPath)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o644 {
			t.Fatalf("plan permissions = %o, want 644", info.Mode().Perm())
		}
	})

	for _, writeTo := range []string{"../escape.eus", "invalid.txt"} {
		t.Run("reject "+writeTo, func(t *testing.T) {
			params := map[string]any{}
			for key, value := range planParams {
				params[key] = value
			}
			params["write_to"] = writeTo
			res, err := tool.Execute(params)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if res.Success {
				t.Fatalf("expected write_to %q to fail", writeTo)
			}
		})
	}

	t.Run("reject symlink escape", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("directory symlink setup is not portable on Windows")
		}
		external := t.TempDir()
		linkPath := filepath.Join(workDir, "outside")
		if err := os.Symlink(external, linkPath); err != nil {
			t.Skipf("cannot create symlink: %v", err)
		}
		params := map[string]any{}
		for key, value := range planParams {
			params[key] = value
		}
		params["write_to"] = "outside/escape.eus"
		res, err := tool.Execute(params)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res.Success {
			t.Fatal("expected symlink escape to fail")
		}
		if _, err := os.Stat(filepath.Join(external, "escape.eus")); !os.IsNotExist(err) {
			t.Fatalf("unexpected escaped output: stat error = %v", err)
		}
	})

	for _, params := range []map[string]any{
		{"action": "plan", "goal": "missing targets"},
		{"action": "plan", "targets": []string{"pkg/a.go"}},
	} {
		res, err := tool.Execute(params)
		if err != nil {
			t.Fatalf("unexpected error for missing plan input: %v", err)
		}
		if res.Success || strings.TrimSpace(res.Error) == "" {
			t.Fatalf("expected clean missing-input failure, got %#v", res)
		}
	}
}

func TestEusociaTool_RealExecSmoke(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell stub requires POSIX sh")
	}
	workDir := t.TempDir()
	binDir := t.TempDir()
	exe := filepath.Join(binDir, "fake-buckley")
	script := "#!/bin/sh\nprintf '{\"ok\":true,\"argv\":['\nfirst=1\nfor a in \"$@\"; do\n  if [ \"$first\" = 0 ]; then printf ','; fi\n  first=0\n  printf '\"%s\"' \"$a\"\ndone\nprintf ']}\n'\n"
	if err := os.WriteFile(exe, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	tool := &EusociaTool{Executable: exe}
	tool.SetWorkDir(workDir)
	res, err := tool.Execute(map[string]any{"action": "runs"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !res.Success {
		t.Fatalf("expected success, got %q", res.Error)
	}
	parsed, ok := res.Data["json"].(map[string]any)
	if !ok {
		raw, _ := json.Marshal(res.Data)
		t.Fatalf("expected parsed json map, got %s", raw)
	}
	if okVal, _ := parsed["ok"].(bool); !okVal {
		t.Fatalf("parsed json ok = %v, want true", parsed["ok"])
	}
}

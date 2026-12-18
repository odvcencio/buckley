package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"
)

func swarmLine(t *testing.T, id, kind string, data string) string {
	t.Helper()
	sum := sha256.Sum256([]byte(data))
	rec := map[string]any{"v": 1, "id": id, "kind": kind, "sha256": hex.EncodeToString(sum[:]), "data": json.RawMessage(data)}
	b, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestReadSwarmStream_Interruption(t *testing.T) {
	id := "s1"
	input := swarmLine(t, id, "worker", `{"index":0,"x":1}`) + "\n"
	var got []int
	out, err := readSwarmStream(strings.NewReader(input), id, func(idx int) { got = append(got, idx) })
	if err == nil {
		t.Fatal("expected error")
	}
	if len(got) != 1 || got[0] != 0 {
		t.Fatalf("onWorker %v", got)
	}
	var env struct {
		Success bool   `json:"success"`
		Error   string `json:"error"`
		Data    struct {
			Workers []json.RawMessage `json:"workers"`
		} `json:"data"`
	}
	if err := json.Unmarshal(out, &env); err != nil {
		t.Fatal(err)
	}
	if env.Success || env.Error == "" || len(env.Data.Workers) != 1 || !bytes.Contains(env.Data.Workers[0], []byte(`"index":0`)) {
		t.Fatalf("partial %+v out=%s", env, out)
	}
}

func TestReadSwarmStream_WrongDigest(t *testing.T) {
	id := "s2"
	data := `{"index":0}`
	rec := map[string]any{"v": 1, "id": id, "kind": "worker", "sha256": strings.Repeat("0", 64), "data": json.RawMessage(data)}
	b, _ := json.Marshal(rec)
	called := false
	out, err := readSwarmStream(strings.NewReader(string(b)+"\n"), id, func(int) { called = true })
	if err == nil || called {
		t.Fatalf("err=%v called=%v", err, called)
	}
	if !bytes.Contains(out, []byte(`"workers":[]`)) {
		t.Fatalf("out=%s", out)
	}

}

func TestReadSwarmStream_Duplicate(t *testing.T) {
	id := "s3"
	line := swarmLine(t, id, "worker", `{"index":1,"v":"a"}`)
	input := line + "\n" + line + "\n" + swarmLine(t, id, "final", `{"success":true,"error":"","data":{}}`) + "\n"
	var got []int
	out, err := readSwarmStream(strings.NewReader(input), id, func(idx int) { got = append(got, idx) })
	if err == nil || len(got) != 1 || got[0] != 1 {
		t.Fatalf("duplicate err=%v, received=%v", err, got)
	}
	if !bytes.Contains(out, []byte(`"index":1`)) || !bytes.Contains(out, []byte("duplicate")) {
		t.Fatalf("out=%s", out)
	}
}

func TestReadSwarmStream_FinalNoNewline(t *testing.T) {
	id := "s4"
	final := `{"success":true,"error":"","data":{"receipt_count":1}}`
	input := swarmLine(t, id, "worker", `{"index":0}`) + "\n" + swarmLine(t, id, "final", final)
	out, err := readSwarmStream(strings.NewReader(input), id, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(out, []byte(`"workers":[{"index":0}]`)) {
		t.Fatalf("out=%s", out)
	}
}

func TestReadSwarmStream_MissingReceiptPreservesPatch(t *testing.T) {
	input := swarmLine(t, "s5", "worker", `{"index":1}`) + "\n" + swarmLine(t, "s5", "final", `{"success":true,"data":{"receipt_count":2,"patch":"kept"}}`)
	out, err := readSwarmStream(strings.NewReader(input), "s5", nil)
	if err == nil || !bytes.Contains(out, []byte(`"success":false`)) || !bytes.Contains(out, []byte(`"patch":"kept"`)) || !bytes.Contains(out, []byte(`"index":1`)) {
		t.Fatalf("incomplete stream: %s, %v", out, err)
	}
}

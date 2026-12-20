package tool

import (
	"testing"

	"m31labs.dev/buckley/pkg/tool/builtin"
)

type lateRegisterSettingsTool struct {
	workDir string
	readRoots []string
	deniedReadPaths []string
	env map[string]string
}

func (*lateRegisterSettingsTool) Name() string { return "late-settings" }
func (*lateRegisterSettingsTool) Description() string { return "" }
func (*lateRegisterSettingsTool) Parameters() builtin.ParameterSchema { return builtin.ParameterSchema{} }
func (*lateRegisterSettingsTool) Execute(map[string]any) (*builtin.Result, error) { return nil, nil }
func (t *lateRegisterSettingsTool) SetWorkDir(v string) { t.workDir = v }
func (t *lateRegisterSettingsTool) SetReadRoots(v []string) { t.readRoots = append([]string(nil), v...) }
func (t *lateRegisterSettingsTool) SetDeniedReadPaths(v []string) { t.deniedReadPaths = append([]string(nil), v...) }
func (t *lateRegisterSettingsTool) SetEnv(v map[string]string) {
	t.env = make(map[string]string, len(v))
	for k, value := range v { t.env[k] = value }
}

func TestRegisterAppliesPersistedConfinementSettings(t *testing.T) {
	r := NewEmptyRegistry()
	r.SetWorkDir(".")
	r.SetReadRoots([]string{"/allowed/read"})
	r.SetDeniedReadPaths([]string{"/denied"})
	r.SetEnv(map[string]string{"TEST_SETTING": "value"})

	tool := &lateRegisterSettingsTool{}
	r.Register(tool)
	if tool.workDir == "" { t.Fatal("work directory was not applied") }
	if len(tool.readRoots) != 1 || tool.readRoots[0] != "/allowed/read" { t.Fatalf("read roots = %v", tool.readRoots) }
	if len(tool.deniedReadPaths) != 1 || tool.deniedReadPaths[0] != "/denied" { t.Fatalf("denied paths = %v", tool.deniedReadPaths) }
	if tool.env["TEST_SETTING"] != "value" { t.Fatalf("environment = %v", tool.env) }
}

var _ Tool = (*lateRegisterSettingsTool)(nil)
var _ interface { SetWorkDir(string); SetReadRoots([]string); SetDeniedReadPaths([]string); SetEnv(map[string]string) } = (*lateRegisterSettingsTool)(nil)

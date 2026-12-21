//go:build buckley_slim

package builtin

// ExcelTool is the stub Excel tool used in buckley_slim builds.
type ExcelTool struct{ workDirAware }

func (t *ExcelTool) Name() string {
	return "excel"
}

func (t *ExcelTool) Description() string {
	return "Read, write, and manage Excel workbooks (.xlsx only): unavailable in buckley_slim builds."
}

func (t *ExcelTool) Parameters() ParameterSchema {
	return ParameterSchema{
		Type: "object",
		Properties: map[string]PropertySchema{
			"action":    {Type: "string", Description: "read, write, write_formula, list_sheets, create_sheet, delete_sheet, get_info"},
			"file_path": {Type: "string", Description: "Path to the .xlsx file"},
		},
		Required: []string{"action", "file_path"},
	}
}

func (t *ExcelTool) Execute(params map[string]any) (*Result, error) {
	return &Result{
		Success: false,
		Error:   "excel tool unavailable: built with -tags buckley_slim without Excel support",
	}, nil
}

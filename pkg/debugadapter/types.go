package debugadapter

import "time"

// Config controls the managed Delve DAP process.
type Config struct {
	Workspace       string
	Package         string
	DelvePath       string
	Environment     []string
	RequestTimeout  time.Duration
	MaxMessageBytes int
}

type Breakpoint struct {
	File string
	Line int
}
type Event struct {
	Event string
	Body  map[string]interface{}
}

type response struct {
	Seq        int                    `json:"seq"`
	Type       string                 `json:"type"`
	RequestSeq int                    `json:"request_seq"`
	Success    bool                   `json:"success"`
	Message    string                 `json:"message"`
	Body       map[string]interface{} `json:"body"`
}
type packet struct {
	Seq        int                    `json:"seq"`
	Type       string                 `json:"type"`
	Command    string                 `json:"command,omitempty"`
	Arguments  interface{}            `json:"arguments,omitempty"`
	RequestSeq int                    `json:"request_seq,omitempty"`
	Success    bool                   `json:"success,omitempty"`
	Message    string                 `json:"message,omitempty"`
	Event      string                 `json:"event,omitempty"`
	Body       map[string]interface{} `json:"body,omitempty"`
}

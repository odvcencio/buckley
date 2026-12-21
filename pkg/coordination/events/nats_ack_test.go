//go:build !buckley_slim

package events

import (
	"errors"
	"testing"

	nats "github.com/nats-io/nats.go"
)

type ackNakTestMsg struct {
	ackCalls int
	nakCalls int
}

func (m *ackNakTestMsg) Ack(...nats.AckOpt) error {
	m.ackCalls++
	return nil
}

func (m *ackNakTestMsg) Nak(...nats.AckOpt) error {
	m.nakCalls++
	return nil
}

func TestAckOrNakJetStreamMsg(t *testing.T) {
	tests := []struct {
		name       string
		handlerErr error
		wantAck    int
		wantNak    int
	}{
		{name: "ack successful handler", wantAck: 1},
		{name: "nak failed handler", handlerErr: errors.New("handler failed"), wantNak: 1},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			msg := &ackNakTestMsg{}
			ackOrNakJetStreamMsg(msg, tt.handlerErr)
			if msg.ackCalls != tt.wantAck {
				t.Errorf("Ack() called %d times, want %d", msg.ackCalls, tt.wantAck)
			}
			if msg.nakCalls != tt.wantNak {
				t.Errorf("Nak() called %d times, want %d", msg.nakCalls, tt.wantNak)
			}
		})
	}
}

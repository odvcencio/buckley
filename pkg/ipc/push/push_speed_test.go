package push

import (
	"context"
	"testing"
)

func TestService_SendBatch_Empty(t *testing.T) {
	service := &Service{}
	err := service.sendBatch(context.Background(), nil, &Notification{
		Title: "invalid payload",
		Data:  map[string]any{"unsupported": make(chan int)},
	})
	if err != nil {
		t.Fatalf("sendBatch() with no subscriptions returned error: %v", err)
	}
}

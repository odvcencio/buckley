package model

import (
	"strings"
	"testing"
)

func TestGooglePartStream_SignedTextAndFunctionBoundaries(t *testing.T) {
	var stream googlePartStream
	for range 1000 {
		stream.append(googlePart{Text: "x"})
	}
	stream.append(googlePart{Text: "!", ThoughtSignature: "sig"})
	stream.append(googlePart{Text: "next"})
	stream.append(googlePart{FunctionCall: &googleFunctionCall{Name: "f"}})
	stream.append(googlePart{Text: "last"})
	parts, ok := googleNativeParts(Message{ReasoningDetails: googlePartsDetail(stream.parts)})
	if !ok || len(parts) != 4 || parts[0].Text != strings.Repeat("x", 1000)+"!" || parts[0].ThoughtSignature != "sig" || parts[1].Text != "next" || parts[2].FunctionCall == nil || parts[3].Text != "last" {
		t.Fatalf("unexpected replay: %#v", parts)
	}
}

package servo

import (
	"io"
	"net"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"
	browserdpb "m31labs.dev/buckley/pkg/browser/adapters/servo/proto"
)

func TestWriteEnvelope_RoundTrip(t *testing.T) {
	server, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	conn, err := net.DialTimeout("tcp", server.Addr().String(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	peer, err := server.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer peer.Close()
	if err := peer.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	want := &browserdpb.Envelope{Message: &browserdpb.Envelope_Request{Request: &browserdpb.Request{RequestId: "rpc"}}}
	for _, writer := range []net.Conn{conn, struct{ net.Conn }{conn}} {
		if err := writeEnvelope(writer, want); err != nil {
			t.Fatal(err)
		}
		got, err := readEnvelope(peer)
		if err != nil || !proto.Equal(got, want) {
			t.Fatalf("readEnvelope after %T write = %v, %v", writer, got, err)
		}
	}
}

type shortConn struct {
	net.Conn
	err error
}

func (c shortConn) Write(p []byte) (int, error) { return 0, c.err }

func TestWriteEnvelope_ShortWrite(t *testing.T) {
	for _, tc := range []struct{ err, want error }{
		{nil, io.ErrShortWrite},
		{io.ErrClosedPipe, io.ErrClosedPipe},
	} {
		if err := writeEnvelope(shortConn{err: tc.err}, &browserdpb.Envelope{}); err != tc.want {
			t.Errorf("writeEnvelope returned %v, want %v", err, tc.want)
		}
	}
}

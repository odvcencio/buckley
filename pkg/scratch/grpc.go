package scratch

import (
	"fmt"
	"net"
	"strings"
	"sync"
	"time"

	"m31labs.dev/corkscrewdb"
)

// grpcServeStartTimeout bounds how long StartGRPCServer waits for Serve to
// enter its accept loop (or fail) before declaring startup a failure.
const grpcServeStartTimeout = 5 * time.Second

// GRPCServer serves a CorkScrewDB-backed scratch Store over loopback TCP gRPC
// so worker processes can read and write shared scratch state concurrently.
type GRPCServer struct {
	ln        net.Listener
	addr      string
	done      chan struct{}
	errCh     chan error
	closeOnce sync.Once
	closeErr  error
}

// serveStartListener wraps a listener and signals when Serve first enters
// its accept loop, so StartGRPCServer can distinguish a serving process
// from one whose Serve call failed immediately.
type serveStartListener struct {
	net.Listener
	started chan struct{}
	once    sync.Once
}

func (l *serveStartListener) Accept() (net.Conn, error) {
	l.once.Do(func() { close(l.started) })
	return l.Listener.Accept()
}

// StartGRPCServer binds a loopback gRPC listener for store's CorkScrewDB
// instance. Returns an error if store is disabled, not backed by
// CorkScrewDB, is a remote client store, is closed, or if the underlying
// Serve call fails during startup.
func StartGRPCServer(store Store) (*GRPCServer, error) {
	cs, ok := store.(*corkscrewStore)
	if !ok || cs == nil {
		return nil, fmt.Errorf("scratch: store is not backed by CorkScrewDB")
	}
	if cs.remote {
		return nil, fmt.Errorf("scratch: cannot serve a remote store over gRPC: remote stores are clients, not servers")
	}
	if cs.db == nil {
		return nil, fmt.Errorf("scratch: store is not backed by CorkScrewDB")
	}
	if cs.isClosed() {
		return nil, fmt.Errorf("scratch: cannot serve a closed store: %w", errClosed)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("scratch: listen grpc: %w", err)
	}
	tracked := &serveStartListener{Listener: ln, started: make(chan struct{})}
	srv := &GRPCServer{
		ln:    ln,
		addr:  ln.Addr().String(),
		done:  make(chan struct{}),
		errCh: make(chan error, 1),
	}
	db := cs.db
	go func() {
		defer close(srv.done)
		srv.errCh <- db.Serve(tracked)
	}()
	select {
	case <-tracked.started:
		// Serve entered its accept loop; surface a failure that raced with it.
		select {
		case serveErr := <-srv.errCh:
			<-srv.done
			_ = ln.Close()
			if serveErr != nil {
				return nil, fmt.Errorf("scratch: serve grpc: %w", serveErr)
			}
			return nil, fmt.Errorf("scratch: serve grpc: exited before accepting connections")
		default:
			return srv, nil
		}
	case serveErr := <-srv.errCh:
		<-srv.done
		_ = ln.Close()
		if serveErr != nil {
			return nil, fmt.Errorf("scratch: serve grpc: %w", serveErr)
		}
		return nil, fmt.Errorf("scratch: serve grpc: exited before accepting connections")
	case <-time.After(grpcServeStartTimeout):
		_ = ln.Close()
		select {
		case <-srv.done:
		case <-time.After(500 * time.Millisecond):
		}
		return nil, fmt.Errorf("scratch: serve grpc: timed out waiting for server to start")
	}
}

// Addr returns the host:port address workers can pass to OpenRemote.
func (s *GRPCServer) Addr() string {
	if s == nil {
		return ""
	}
	return s.addr
}

// Close stops accepting new connections and waits briefly for the server loop
// to unwind.
func (s *GRPCServer) Close() error {
	if s == nil {
		return nil
	}
	s.closeOnce.Do(func() {
		// If Serve already exited on its own, its error is a spontaneous
		// failure worth propagating; if we are closing the listener, the
		// resulting Serve error is expected shutdown noise.
		alreadyDone := false
		if s.done != nil {
			select {
			case <-s.done:
				alreadyDone = true
			default:
			}
		}
		if s.ln != nil {
			s.closeErr = s.ln.Close()
		}
		if s.done == nil {
			return
		}
		select {
		case <-s.done:
		case <-time.After(500 * time.Millisecond):
			return
		}
		if s.errCh == nil {
			return
		}
		select {
		case serveErr := <-s.errCh:
			if alreadyDone {
				if serveErr != nil {
					s.closeErr = fmt.Errorf("scratch: serve grpc: %w", serveErr)
				} else {
					s.closeErr = nil
				}
			}
		default:
		}
	})
	return s.closeErr
}

// OpenRemote connects to a remote CorkScrewDB gRPC endpoint and wraps the
// configured collection as a Store.
func OpenRemote(addr string, opts Options) (Store, error) {
	if opts.Disabled || IsDisabledByEnv() {
		return NewDisabledStore(), nil
	}
	trimmed := strings.TrimSpace(addr)
	if trimmed == "" {
		return nil, fmt.Errorf("scratch: remote grpc address is required")
	}
	collName := strings.TrimSpace(opts.Collection)
	if collName == "" {
		collName = "scratch"
	}

	var (
		db   *corkscrewdb.DB
		prov corkscrewdb.EmbeddingProvider
		err  error
	)
	if strings.TrimSpace(opts.Embedder) != "" || opts.EmbedderDim > 0 {
		prov, err = OpenProvider(opts.Embedder, opts.EmbedderDim, opts.ModelsDir)
		if err != nil {
			return nil, fmt.Errorf("scratch: open remote embedder provider: %w", err)
		}
		db, err = corkscrewdb.Connect(trimmed, corkscrewdb.WithProvider(prov))
	} else {
		db, err = corkscrewdb.Connect(trimmed)
	}
	if err != nil {
		if prov != nil {
			_ = prov.Close()
		}
		return nil, fmt.Errorf("scratch: connect grpc %q: %w", trimmed, err)
	}
	coll := db.Collection(collName, corkscrewdb.WithEosOmniDefaults())
	return &corkscrewStore{
		db:       db,
		coll:     coll,
		provider: prov,
		remote:   true,
	}, nil
}

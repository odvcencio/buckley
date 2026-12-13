package scratch

import (
	"fmt"
	"net"
	"strings"
	"sync"
	"time"

	"m31labs.dev/corkscrewdb"
)

// GRPCServer serves a CorkScrewDB-backed scratch Store over loopback TCP gRPC
// so worker processes can read and write shared scratch state concurrently.
type GRPCServer struct {
	ln        net.Listener
	addr      string
	done      chan struct{}
	closeOnce sync.Once
}

// StartGRPCServer binds a loopback gRPC listener for store's CorkScrewDB
// instance. Returns an error if store is disabled or not backed by
// CorkScrewDB.
func StartGRPCServer(store Store) (*GRPCServer, error) {
	cs, ok := store.(*corkscrewStore)
	if !ok || cs == nil || cs.db == nil {
		return nil, fmt.Errorf("scratch: store is not backed by CorkScrewDB")
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("scratch: listen grpc: %w", err)
	}
	srv := &GRPCServer{
		ln:   ln,
		addr: ln.Addr().String(),
		done: make(chan struct{}),
	}
	db := cs.db
	go func() {
		defer close(srv.done)
		_ = db.Serve(ln)
	}()
	return srv, nil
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
	var closeErr error
	s.closeOnce.Do(func() {
		if s.ln != nil {
			closeErr = s.ln.Close()
		}
		if s.done != nil {
			select {
			case <-s.done:
			case <-time.After(500 * time.Millisecond):
			}
		}
	})
	return closeErr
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

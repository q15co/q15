package app

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/q15co/q15/libs/proxy-contract/approval"
)

func startApprovalSocket(
	ctx context.Context,
	path string,
	handle func(context.Context, approval.EgressRequest) approval.EgressResult,
	outcomes func([]string) []approval.Outcome,
	watchUnread func(context.Context, func(int) bool),
	errs chan<- error,
) (func(), error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	if info, err := os.Lstat(path); err == nil {
		if info.Mode()&os.ModeSocket == 0 {
			return nil, errors.New("egress approval path is not a Unix socket")
		}
		conn, dialErr := net.DialTimeout("unix", path, time.Second)
		if dialErr == nil {
			_ = conn.Close()
			return nil, errors.New("egress approval socket is already serving")
		}
		if !errors.Is(dialErr, syscall.ECONNREFUSED) {
			return nil, dialErr
		}
		if err := os.Remove(path); err != nil {
			return nil, err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		_ = listener.Close()
		return nil, err
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+approval.Endpoint, func(w http.ResponseWriter, r *http.Request) {
		var request approval.EgressRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&request); err != nil {
			http.Error(w, "invalid approval request", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(handle(r.Context(), request))
	})
	mux.HandleFunc("POST "+approval.OutcomesEndpoint, func(w http.ResponseWriter, r *http.Request) {
		var ids []string
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&ids); err != nil ||
			len(ids) > approval.MaxOutcomeIDs {
			http.Error(w, "invalid approval outcome lookup", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(outcomes(ids))
	})
	if watchUnread != nil {
		mux.HandleFunc(
			"GET "+approval.UnreadEndpoint,
			func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/x-ndjson")
				w.Header().Set("Cache-Control", "no-store")
				controller := http.NewResponseController(w)
				encoder := json.NewEncoder(w)
				watchUnread(r.Context(), func(count int) bool {
					return controller.SetWriteDeadline(time.Now().Add(2*time.Second)) == nil &&
						encoder.Encode(count) == nil && controller.Flush() == nil &&
						controller.SetWriteDeadline(time.Time{}) == nil
				})
			},
		)
	}
	server := &http.Server{
		Handler: mux, ReadHeaderTimeout: time.Second, ReadTimeout: 2 * time.Second,
		WriteTimeout: 20 * time.Second, IdleTimeout: 10 * time.Second,
		BaseContext: func(net.Listener) context.Context { return ctx },
	}
	go func() {
		if err := server.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
			errs <- err
		}
	}()
	return func() { _ = server.Close() }, nil
}

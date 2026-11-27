package pprof

import (
	"net/http"
	"net/http/pprof"
	"runtime"
	"time"
)

const (
	BindAddr = "127.0.0.1:6060"

	readHeaderTimeout = 10 * time.Second

	mutexProfileFraction  = 100
	blockProfileRateNanos = int(10 * time.Microsecond)
)

func NewServer() *http.Server {
	runtime.SetMutexProfileFraction(mutexProfileFraction)
	runtime.SetBlockProfileRate(blockProfileRateNanos)

	mux := http.NewServeMux()
	mux.HandleFunc("/debug/pprof/", pprof.Index)
	mux.HandleFunc("/debug/pprof/cmdline", pprof.Cmdline)
	mux.HandleFunc("/debug/pprof/profile", pprof.Profile)
	mux.HandleFunc("/debug/pprof/symbol", pprof.Symbol)
	mux.HandleFunc("/debug/pprof/trace", pprof.Trace)

	return &http.Server{
		Addr:              BindAddr,
		Handler:           mux,
		ReadHeaderTimeout: readHeaderTimeout,
	}
}

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/tapirtests/assistant/internal/api"
	"github.com/tapirtests/assistant/internal/generation"
	"github.com/tapirtests/assistant/internal/provider"
	"github.com/tapirtests/assistant/internal/workspace"
)

func main() {
	project := flag.String("project", ".", "directory containing tapir.json")
	addr := flag.String("listen", "127.0.0.1:8090", "loopback listen address")
	flag.Parse()
	if err := serve(*project, *addr); err != nil {
		log.Fatal(err)
	}
}
func serve(dir, addr string) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil || !net.ParseIP(host).IsLoopback() {
		return errors.New("listen requires a numeric loopback address and port")
	}
	store, err := workspace.New(dir)
	if err != nil {
		return err
	}
	initial, err := store.Read()
	if err != nil {
		return err
	}
	if err = generation.Validate(initial); err != nil {
		return err
	}
	client, err := modelClient()
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	srv := http.Server{Handler: api.New(store, client), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 6 * time.Minute, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 16384, BaseContext: func(net.Listener) context.Context { return ctx }}
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ln) }()
	fmt.Println("http://" + ln.Addr().String())
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return srv.Shutdown(shutdown)
}

func modelClient() (*provider.Client, error) {
	model := os.Getenv("TAPIR_LLM_MODEL")
	switch os.Getenv("TAPIR_LLM_PROVIDER") {
	case "", "openai-compatible":
		return provider.New(os.Getenv("TAPIR_LLM_BASE_URL"), model, os.Getenv("TAPIR_LLM_API_KEY"))
	case "gigachat":
		return provider.NewGigaChat(provider.GigaChatConfig{
			Model:   model,
			KeyFile: os.Getenv("TAPIR_LLM_GIGACHAT_KEY_FILE"),
			Scope:   os.Getenv("TAPIR_LLM_GIGACHAT_SCOPE"),
			CAFile:  os.Getenv("TAPIR_LLM_GIGACHAT_CA_FILE"),
		})
	default:
		return nil, errors.New("TAPIR_LLM_PROVIDER must be openai-compatible or gigachat")
	}
}

package main

import (
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"time"

	"github.com/tapirtests/assistant/examples/demoapi"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:8080", "HTTP listen address")
	defective := flag.Bool("defective", false, "intentionally violate the fixture contracts")
	flag.Parse()
	server := &http.Server{
		Addr: *addr, Handler: demoapi.New(*defective), ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout: 10 * time.Second, WriteTimeout: 10 * time.Second,
	}
	listener, err := net.Listen("tcp", *addr)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("http://%s\n", listener.Addr())
	log.Fatal(server.Serve(listener))
}

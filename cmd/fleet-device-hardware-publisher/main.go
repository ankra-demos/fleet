package main

import (
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"strconv"
	"time"

	"go.datum.net/fleet/internal/devicehardwarepublisher"
)

func run(args []string) error {
	flags := flag.NewFlagSet("fleet-device-hardware-publisher", flag.ContinueOnError)
	config := flags.String("config", "", "required protected publisher JSON configuration")
	listen := flags.String("listen-address", ":9090", "internal metrics listen address")
	if e := flags.Parse(args); e != nil {
		return e
	}
	_, port, e := net.SplitHostPort(*listen)
	portNumber, portErr := strconv.Atoi(port)
	if e != nil || portErr != nil || portNumber < 1 || portNumber > 65535 || *config == "" || flags.NArg() != 0 {
		return fmt.Errorf("--config and a valid --listen-address are required")
	}
	p, e := devicehardwarepublisher.New(*config)
	if e != nil {
		return e
	}
	server := &http.Server{Addr: *listen, Handler: p, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 5 * time.Second, WriteTimeout: 35 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 8192}
	return server.ListenAndServe()
}
func main() {
	if e := run(os.Args[1:]); e != nil {
		fmt.Fprintln(os.Stderr, "publisher stopped:", e)
		os.Exit(1)
	}
}

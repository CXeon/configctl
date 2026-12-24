package main

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/CXeon/configctl/internal/configcompiler"
	clientv3 "go.etcd.io/etcd/client/v3"
)

// main wires the production collaborators into the command application:
// the sops-backed decryptor, the real etcd client constructor, the https-only
// endpoint policy, the wall clock and a context cancelled by SIGINT/SIGTERM.
func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	configctl := &application{
		stdout:               os.Stdout,
		stderr:               os.Stderr,
		decryptor:            configcompiler.SOPSDecryptor{Binary: "sops"},
		newEtcdClient:        newEtcdClient,
		validateEtcdEndpoint: httpsEndpoint,
		now:                  time.Now,
	}
	os.Exit(configctl.run(ctx, os.Args[1:]))
}

// newEtcdClient builds the production etcd client from resolved options:
// environment credentials enable authentication when both are set, and any
// TLS material turns the connection into TLS.
func newEtcdClient(options etcdOptions) (*clientv3.Client, error) {
	config := clientv3.Config{
		Endpoints:   options.Endpoints,
		DialTimeout: 5 * time.Second,
	}
	if options.Username != "" {
		config.Username = options.Username
		config.Password = options.Password
	}
	tlsConfig, err := options.tlsConfig()
	if err != nil {
		return nil, err
	}
	config.TLS = tlsConfig
	return clientv3.New(config)
}

// httpsEndpoint enforces the production endpoint policy: every endpoint must
// be a valid URL using the https:// scheme with a non-empty host. Plaintext
// loopback endpoints are a property of the embedded test servers and are
// admitted only by the test-injected validator.
func httpsEndpoint(endpoint string) error {
	parsed, err := url.Parse(endpoint)
	if err != nil {
		return fmt.Errorf("endpoint %q is not a valid URL", endpoint)
	}
	if parsed.Scheme != "https" {
		return fmt.Errorf("endpoint %q must use the https:// scheme", endpoint)
	}
	if parsed.Hostname() == "" {
		return fmt.Errorf("endpoint %q must include a host", endpoint)
	}
	return nil
}

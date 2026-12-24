package cli

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"flag"
	"fmt"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/CXeon/configctl/internal/publisher"
	clientv3 "go.etcd.io/etcd/client/v3"
)

// EtcdOptions carries the resolved etcd connection parameters. Username and
// Password originate only from the ETCD_USERNAME and ETCD_PASSWORD
// environment variables; no command line flag ever carries credentials.
type EtcdOptions struct {
	Endpoints []string
	CACert    string
	Cert      string
	Key       string
	Username  string
	Password  string
}

// NewEtcdClient builds the production etcd client from resolved options:
// environment credentials enable authentication when both are set, and any
// TLS material turns the connection into TLS.
func NewEtcdClient(options EtcdOptions) (*clientv3.Client, error) {
	cfg := clientv3.Config{
		Endpoints:   options.Endpoints,
		DialTimeout: 5 * time.Second,
	}
	if options.Username != "" {
		cfg.Username = options.Username
		cfg.Password = options.Password
	}
	tlsConfig, err := options.TLSConfig()
	if err != nil {
		return nil, err
	}
	cfg.TLS = tlsConfig
	return clientv3.New(cfg)
}

// HTTPSEndpoint enforces the production endpoint policy: every endpoint must
// be a valid URL using the https:// scheme with a non-empty host.
func HTTPSEndpoint(endpoint string) error {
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

// TLSConfig builds the TLS configuration for the etcd connection. No TLS
// material yields a nil config.
func (o EtcdOptions) TLSConfig() (*tls.Config, error) {
	if o.CACert == "" && o.Cert == "" {
		return nil, nil
	}
	cfg := &tls.Config{MinVersion: tls.VersionTLS12}
	if o.CACert != "" {
		pemBytes, err := os.ReadFile(o.CACert)
		if err != nil {
			return nil, fmt.Errorf("read CA certificate: %w", err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pemBytes) {
			return nil, fmt.Errorf("CA certificate file %q holds no PEM certificate", o.CACert)
		}
		cfg.RootCAs = pool
	}
	if o.Cert != "" {
		pair, err := tls.LoadX509KeyPair(o.Cert, o.Key)
		if err != nil {
			return nil, fmt.Errorf("load client certificate: %w", err)
		}
		cfg.Certificates = []tls.Certificate{pair}
	}
	return cfg, nil
}

// runPublish compiles the source project, publishes it as one immutable
// release through a freshly constructed etcd client and prints only the
// project identity and the release id.
func (a *App) runPublish(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("publish", flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	source := sourceFlags(fs)
	etcd := etcdFlagValues(fs)
	timeout := timeoutFlag(fs)
	var releaseID string
	fs.StringVar(&releaseID, "release-id", "", "git object id of the published release")
	if err := fs.Parse(args); err != nil {
		return &flaggedError{err}
	}
	if err := rejectPositionalArgs(fs); err != nil {
		return err
	}
	if err := validateTimeout(*timeout); err != nil {
		return err
	}
	if err := validateReleaseID(releaseID); err != nil {
		return err
	}
	root, scope, err := source.resolve()
	if err != nil {
		return err
	}
	options, err := a.resolveEtcdOptions(etcd)
	if err != nil {
		return err
	}
	runCtx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()
	compiled, err := a.compileSource(runCtx, root, scope)
	if err != nil {
		return err
	}
	client, err := a.NewEtcdClient(options)
	if err != nil {
		return fmt.Errorf("create etcd client: %w", err)
	}
	defer func() { _ = client.Close() }()
	if err := publisher.New(client).Publish(runCtx, compiled, releaseID, a.Now()); err != nil {
		return err
	}
	fmt.Fprintf(a.Stdout, "published project %s/%s/%s/%s release %s\n",
		scope.Env, scope.Cluster, scope.Company, scope.Project, releaseID)
	return nil
}

// runRollback verifies the stored release through a freshly constructed etcd
// client, activates it and prints only the project identity and the release
// id. It never reads the source tree.
func (a *App) runRollback(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("rollback", flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	scope := &scopeOptions{}
	scopeFlags(fs, scope)
	etcd := etcdFlagValues(fs)
	timeout := timeoutFlag(fs)
	var releaseID string
	fs.StringVar(&releaseID, "release-id", "", "git object id of the activated release")
	if err := fs.Parse(args); err != nil {
		return &flaggedError{err}
	}
	if err := rejectPositionalArgs(fs); err != nil {
		return err
	}
	if err := validateTimeout(*timeout); err != nil {
		return err
	}
	if err := validateReleaseID(releaseID); err != nil {
		return err
	}
	projectScope, err := scope.resolve()
	if err != nil {
		return err
	}
	options, err := a.resolveEtcdOptions(etcd)
	if err != nil {
		return err
	}
	runCtx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()
	client, err := a.NewEtcdClient(options)
	if err != nil {
		return fmt.Errorf("create etcd client: %w", err)
	}
	defer func() { _ = client.Close() }()
	if err := publisher.New(client).Rollback(runCtx, projectScope, releaseID); err != nil {
		return err
	}
	fmt.Fprintf(a.Stdout, "rolled back project %s/%s/%s/%s to release %s\n",
		projectScope.Env, projectScope.Cluster, projectScope.Company, projectScope.Project, releaseID)
	return nil
}

type etcdFlagOptions struct {
	endpoints string
	cacert    string
	cert      string
	key       string
}

func etcdFlagValues(fs *flag.FlagSet) *etcdFlagOptions {
	options := &etcdFlagOptions{}
	fs.StringVar(&options.endpoints, "endpoints", "", "comma-separated etcd endpoints")
	fs.StringVar(&options.cacert, "cacert", "", "path to the PEM CA certificate of the etcd cluster")
	fs.StringVar(&options.cert, "cert", "", "path to the PEM client certificate")
	fs.StringVar(&options.key, "key", "", "path to the PEM client key")
	return options
}

func (a *App) resolveEtcdOptions(flags *etcdFlagOptions) (EtcdOptions, error) {
	if flags.endpoints == "" {
		return EtcdOptions{}, usagef("--endpoints is required")
	}
	if (flags.cert == "") != (flags.key == "") {
		return EtcdOptions{}, usagef("--cert and --key must be provided together")
	}
	options := EtcdOptions{
		CACert:   flags.cacert,
		Cert:     flags.cert,
		Key:      flags.key,
		Username: os.Getenv("ETCD_USERNAME"),
		Password: os.Getenv("ETCD_PASSWORD"),
	}
	for _, endpoint := range strings.Split(flags.endpoints, ",") {
		endpoint = strings.TrimSpace(endpoint)
		if endpoint == "" {
			return EtcdOptions{}, usagef("--endpoints must not contain an empty endpoint")
		}
		if err := a.ValidateEtcdEndpoint(endpoint); err != nil {
			return EtcdOptions{}, usagef("%v", err)
		}
		options.Endpoints = append(options.Endpoints, endpoint)
	}
	if (options.Username == "") != (options.Password == "") {
		return EtcdOptions{}, usagef("ETCD_USERNAME and ETCD_PASSWORD must be set together")
	}
	return options, nil
}

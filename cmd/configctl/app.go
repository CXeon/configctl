// Command configctl compiles the centralized Git configuration repository
// and publishes immutable releases to the etcd configuration center.
//
// The application splits in two files: this file holds the injectable command
// application (flag parsing, command flows, exit code mapping) while main.go
// holds the production constructor wiring. Output discipline is part of the
// contract: render always prints redacted YAML, publish and rollback print
// only project identifiers and release ids, and error messages never carry
// configuration values.
package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/CXeon/configctl/internal/configcompiler"
	"github.com/CXeon/configctl/internal/configdist"
	"github.com/CXeon/configctl/internal/configpublisher"
	clientv3 "go.etcd.io/etcd/client/v3"
)

// Exit codes returned by application.run.
const (
	exitSuccess = 0
	exitFailure = 1
	exitUsage   = 2

	defaultCommandTimeout = 30 * time.Second
)

// errUsage marks command-line usage failures, which map to exit code 2 while
// every other failure maps to exit code 1.
var errUsage = errors.New("usage error")

// application is the configctl command application. Every collaborator that
// touches the world outside this package — the output streams, the decryptor,
// the etcd client constructor, the endpoint scheme policy and the clock — is
// injected so tests can capture output and pin determinism.
type application struct {
	stdout               io.Writer
	stderr               io.Writer
	decryptor            configcompiler.Decryptor
	newEtcdClient        func(etcdOptions) (*clientv3.Client, error)
	validateEtcdEndpoint func(string) error
	now                  func() time.Time
}

// etcdOptions carries the resolved etcd connection parameters. Username and
// Password originate only from the ETCD_USERNAME and ETCD_PASSWORD
// environment variables; no command line flag ever carries credentials.
type etcdOptions struct {
	Endpoints []string
	CACert    string
	Cert      string
	Key       string
	Username  string
	Password  string
}

// flaggedError wraps a flag.FlagSet parse failure whose diagnostics the flag
// package already wrote to the flag set output, so run maps it to the usage
// exit code without printing a duplicate.
type flaggedError struct{ err error }

func (e *flaggedError) Error() string { return e.err.Error() }
func (e *flaggedError) Unwrap() error { return e.err }

// run dispatches args to one subcommand and maps the outcome to the process
// exit code: 0 on success (including the help command and -h, whose usage is
// already printed), 2 on usage errors, 1 on validation or publishing failures.
func (a *application) run(ctx context.Context, args []string) int {
	if len(args) == 0 {
		a.printCommandUsage(a.stderr)
		return exitUsage
	}
	command, rest := args[0], args[1:]
	var err error
	switch command {
	case "validate":
		err = a.runValidate(ctx, rest)
	case "render":
		err = a.runRender(ctx, rest)
	case "publish":
		err = a.runPublish(ctx, rest)
	case "rollback":
		err = a.runRollback(ctx, rest)
	case "help":
		a.printCommandUsage(a.stdout)
		return exitSuccess
	default:
		fmt.Fprintf(a.stderr, "configctl: unknown command %q\n", command)
		a.printCommandUsage(a.stderr)
		return exitUsage
	}
	if err == nil {
		return exitSuccess
	}
	if errors.Is(err, flag.ErrHelp) {
		return exitSuccess
	}
	var flagged *flaggedError
	if errors.As(err, &flagged) {
		return exitUsage
	}
	fmt.Fprintf(a.stderr, "configctl %s: %v\n", command, err)
	if errors.Is(err, errUsage) {
		return exitUsage
	}
	return exitFailure
}

// runValidate scans, compiles and schema-validates the source project
// without ever contacting etcd, then reports only the number of compiled
// targets.
func (a *application) runValidate(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("validate", flag.ContinueOnError)
	fs.SetOutput(a.stderr)
	source := sourceFlags(fs)
	timeout := timeoutFlag(fs)
	if err := fs.Parse(args); err != nil {
		return &flaggedError{err}
	}
	if err := rejectPositionalArgs(fs); err != nil {
		return err
	}
	if err := validateTimeout(*timeout); err != nil {
		return err
	}
	root, scope, err := source.resolve()
	if err != nil {
		return err
	}
	runCtx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()
	compiled, err := a.compileSource(runCtx, root, scope)
	if err != nil {
		return err
	}
	fmt.Fprintf(a.stdout, "validated %d targets\n", len(compiled.Configs))
	return nil
}

// runRender runs the same compile steps as validate, selects one exact
// target and writes only its redacted YAML rendering.
func (a *application) runRender(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("render", flag.ContinueOnError)
	fs.SetOutput(a.stderr)
	source := sourceFlags(fs)
	timeout := timeoutFlag(fs)
	var service, color, namespace string
	fs.StringVar(&service, "service", "", "service of the rendered target")
	fs.StringVar(&color, "color", "clear", "color of the rendered target")
	fs.StringVar(&namespace, "namespace", "application", "namespace of the rendered target")
	if err := fs.Parse(args); err != nil {
		return &flaggedError{err}
	}
	if err := rejectPositionalArgs(fs); err != nil {
		return err
	}
	if err := validateTimeout(*timeout); err != nil {
		return err
	}
	if service == "" {
		return usagef("--service is required")
	}
	root, scope, err := source.resolve()
	if err != nil {
		return err
	}
	runCtx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()
	compiled, err := a.compileSource(runCtx, root, scope)
	if err != nil {
		return err
	}
	target := configcompiler.Target{Service: service, Color: color, Namespace: namespace}
	effective, ok := compiled.Config(target)
	if !ok {
		return fmt.Errorf("target service %q color %q namespace %q is not declared by the source tree",
			target.Service, target.Color, target.Namespace)
	}
	rendered, err := configcompiler.RenderRedactedYAML(effective)
	if err != nil {
		return err
	}
	_, err = a.stdout.Write(rendered)
	return err
}

// runPublish compiles the source project, publishes it as one immutable
// release through a freshly constructed etcd client and prints only the
// project identity and the release id.
func (a *application) runPublish(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("publish", flag.ContinueOnError)
	fs.SetOutput(a.stderr)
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
	client, err := a.newEtcdClient(options)
	if err != nil {
		return fmt.Errorf("create etcd client: %w", err)
	}
	defer func() { _ = client.Close() }()
	if err := configpublisher.New(client).Publish(runCtx, compiled, releaseID, a.now()); err != nil {
		return err
	}
	fmt.Fprintf(a.stdout, "published project %s/%s/%s/%s release %s\n",
		scope.Env, scope.Cluster, scope.Company, scope.Project, releaseID)
	return nil
}

// runRollback verifies the stored release through a freshly constructed etcd
// client, activates it and prints only the project identity and the release
// id. It never reads the source tree.
func (a *application) runRollback(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("rollback", flag.ContinueOnError)
	fs.SetOutput(a.stderr)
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
	client, err := a.newEtcdClient(options)
	if err != nil {
		return fmt.Errorf("create etcd client: %w", err)
	}
	defer func() { _ = client.Close() }()
	if err := configpublisher.New(client).Rollback(runCtx, projectScope, releaseID); err != nil {
		return err
	}
	fmt.Fprintf(a.stdout, "rolled back project %s/%s/%s/%s to release %s\n",
		projectScope.Env, projectScope.Cluster, projectScope.Company, projectScope.Project, releaseID)
	return nil
}

// compileSource scans, compiles and schema-validates the source project.
// Every command except rollback runs these steps before doing its own work,
// so an invalid tree fails before any etcd connection is opened.
func (a *application) compileSource(ctx context.Context, root string, scope configdist.ProjectScope) (*configcompiler.CompiledProject, error) {
	source, err := configcompiler.Scan(root, scope)
	if err != nil {
		return nil, err
	}
	compiled, err := configcompiler.Compile(ctx, source, a.decryptor)
	if err != nil {
		return nil, err
	}
	if err := configcompiler.ValidateSchemas(source, compiled); err != nil {
		return nil, err
	}
	return compiled, nil
}

// scopeOptions holds the four project scope dimensions shared by every
// command.
type scopeOptions struct {
	env     string
	cluster string
	company string
	project string
}

// scopeFlags registers the project scope flags on fs, writing into options.
// It must be called only while options is not aliased by a copy, because the
// flag package retains the field addresses.
func scopeFlags(fs *flag.FlagSet, options *scopeOptions) {
	fs.StringVar(&options.env, "env", "", "environment dimension of the project scope")
	fs.StringVar(&options.cluster, "cluster", "", "cluster dimension of the project scope")
	fs.StringVar(&options.company, "company", "", "company dimension of the project scope")
	fs.StringVar(&options.project, "project", "", "project dimension of the project scope")
}

// resolve validates that every scope dimension was supplied and satisfies
// the configuration scope segment rules, returning the project scope.
func (o *scopeOptions) resolve() (configdist.ProjectScope, error) {
	for _, dimension := range []struct{ flag, value string }{
		{"--env", o.env},
		{"--cluster", o.cluster},
		{"--company", o.company},
		{"--project", o.project},
	} {
		if dimension.value == "" {
			return configdist.ProjectScope{}, usagef("%s is required", dimension.flag)
		}
	}
	scope := configdist.ProjectScope{Env: o.env, Cluster: o.cluster, Company: o.company, Project: o.project}
	if err := scope.Validate(); err != nil {
		return configdist.ProjectScope{}, usagef("%v", err)
	}
	return scope, nil
}

func timeoutFlag(fs *flag.FlagSet) *time.Duration {
	return fs.Duration("timeout", defaultCommandTimeout, "overall command execution timeout")
}

func validateTimeout(timeout time.Duration) error {
	if timeout <= 0 {
		return usagef("--timeout must be positive")
	}
	return nil
}

// sourceOptions adds the source repository root to the project scope flags.
type sourceOptions struct {
	scopeOptions
	root string
}

// sourceFlags registers the shared source configuration flags on fs.
func sourceFlags(fs *flag.FlagSet) *sourceOptions {
	options := &sourceOptions{}
	fs.StringVar(&options.root, "root", "", "root of the configuration source repository")
	scopeFlags(fs, &options.scopeOptions)
	return options
}

// resolve validates the flags and returns the source root and project scope.
func (o *sourceOptions) resolve() (string, configdist.ProjectScope, error) {
	scope, err := o.scopeOptions.resolve()
	if err != nil {
		return "", configdist.ProjectScope{}, err
	}
	if o.root == "" {
		return "", configdist.ProjectScope{}, usagef("--root is required")
	}
	return o.root, scope, nil
}

// etcdFlagOptions holds the raw etcd connection flag values.
type etcdFlagOptions struct {
	endpoints string
	cacert    string
	cert      string
	key       string
}

// etcdFlagValues registers the etcd connection flags on fs. Username and
// password intentionally have no flags: they are read from the environment
// so credentials never appear in shell history or process listings.
func etcdFlagValues(fs *flag.FlagSet) *etcdFlagOptions {
	options := &etcdFlagOptions{}
	fs.StringVar(&options.endpoints, "endpoints", "", "comma-separated etcd endpoints")
	fs.StringVar(&options.cacert, "cacert", "", "path to the PEM CA certificate of the etcd cluster")
	fs.StringVar(&options.cert, "cert", "", "path to the PEM client certificate")
	fs.StringVar(&options.key, "key", "", "path to the PEM client key")
	return options
}

// resolveEtcdOptions validates the etcd flags, applies the endpoint scheme
// policy through the injected validator and reads the environment
// credentials, returning the resolved connection options.
func (a *application) resolveEtcdOptions(flags *etcdFlagOptions) (etcdOptions, error) {
	if flags.endpoints == "" {
		return etcdOptions{}, usagef("--endpoints is required")
	}
	if (flags.cert == "") != (flags.key == "") {
		return etcdOptions{}, usagef("--cert and --key must be provided together")
	}
	options := etcdOptions{
		CACert:   flags.cacert,
		Cert:     flags.cert,
		Key:      flags.key,
		Username: os.Getenv("ETCD_USERNAME"),
		Password: os.Getenv("ETCD_PASSWORD"),
	}
	for _, endpoint := range strings.Split(flags.endpoints, ",") {
		endpoint = strings.TrimSpace(endpoint)
		if endpoint == "" {
			return etcdOptions{}, usagef("--endpoints must not contain an empty endpoint")
		}
		if err := a.validateEtcdEndpoint(endpoint); err != nil {
			return etcdOptions{}, usagef("%v", err)
		}
		options.Endpoints = append(options.Endpoints, endpoint)
	}
	if (options.Username == "") != (options.Password == "") {
		return etcdOptions{}, usagef("ETCD_USERNAME and ETCD_PASSWORD must be set together")
	}
	return options, nil
}

// tlsConfig builds the TLS configuration for the etcd connection. A CA
// certificate yields a RootCAs pool holding the parsed certificates; a
// client pair yields the client certificate. No TLS material yields a nil
// config, leaving the connection plaintext.
func (o etcdOptions) tlsConfig() (*tls.Config, error) {
	if o.CACert == "" && o.Cert == "" {
		return nil, nil
	}
	config := &tls.Config{MinVersion: tls.VersionTLS12}
	if o.CACert != "" {
		pemBytes, err := os.ReadFile(o.CACert)
		if err != nil {
			return nil, fmt.Errorf("read CA certificate: %w", err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pemBytes) {
			return nil, fmt.Errorf("CA certificate file %q holds no PEM certificate", o.CACert)
		}
		config.RootCAs = pool
	}
	if o.Cert != "" {
		pair, err := tls.LoadX509KeyPair(o.Cert, o.Key)
		if err != nil {
			return nil, fmt.Errorf("load client certificate: %w", err)
		}
		config.Certificates = []tls.Certificate{pair}
	}
	return config, nil
}

// validateReleaseID checks the --release-id value that publish and rollback
// must supply as a lowercase git object id.
func validateReleaseID(releaseID string) error {
	if releaseID == "" {
		return usagef("--release-id is required")
	}
	if err := configdist.ValidateReleaseID(releaseID); err != nil {
		return usagef("--release-id %q is not a lowercase git object id", releaseID)
	}
	return nil
}

// rejectPositionalArgs turns leftover positional arguments into a usage
// error.
func rejectPositionalArgs(fs *flag.FlagSet) error {
	if fs.NArg() > 0 {
		return usagef("%s takes no positional arguments, got %q", fs.Name(), fs.Arg(0))
	}
	return nil
}

// usagef formats a usage error carrying the errUsage sentinel.
func usagef(format string, args ...any) error {
	return fmt.Errorf("%w: %s", errUsage, fmt.Sprintf(format, args...))
}

// printCommandUsage writes the top-level usage summary to w. Error paths use
// stderr; the help command uses stdout so the subcommand list is capturable.
func (a *application) printCommandUsage(w io.Writer) {
	fmt.Fprintln(w, "usage: configctl <command> [flags]")
	fmt.Fprintln(w, "commands: validate, render, publish, rollback")
}

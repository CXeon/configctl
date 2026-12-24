// Package cli implements the configctl command-line application: subcommand
// routing, flag parsing, exit-code mapping, and etcd connection setup.
//
// Output discipline is part of the contract: render always prints redacted
// YAML, publish and rollback print only project identifiers and release ids,
// and error messages never carry configuration values.
package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/CXeon/configctl/internal/compiler"
	"github.com/CXeon/configctl/protocol/v1"
	clientv3 "go.etcd.io/etcd/client/v3"
)

// Exit codes returned by App.Run.
const (
	ExitSuccess = 0
	ExitFailure = 1
	ExitUsage   = 2

	defaultCommandTimeout = 30 * time.Second
)

// errUsage marks command-line usage failures, which map to ExitUsage while
// every other failure maps to ExitFailure.
var errUsage = errors.New("usage error")

// App is the injectable configctl CLI application. Every external collaborator
// — output streams, SOPS decryptor, etcd client constructor, endpoint scheme
// policy, and clock — is injectable for deterministic tests.
type App struct {
	Stdout               io.Writer
	Stderr               io.Writer
	Decryptor            compiler.Decryptor
	NewEtcdClient        func(EtcdOptions) (*clientv3.Client, error)
	ValidateEtcdEndpoint func(string) error
	Now                  func() time.Time
}

// DefaultApp returns an App wired with production collaborators: stdio, the
// sops binary, the real etcd client constructor, the https-only endpoint
// policy, and time.Now.
func DefaultApp() *App {
	return &App{
		Stdout:               os.Stdout,
		Stderr:               os.Stderr,
		Decryptor:            compiler.SOPSDecryptor{Binary: "sops"},
		NewEtcdClient:        NewEtcdClient,
		ValidateEtcdEndpoint: HTTPSEndpoint,
		Now:                  time.Now,
	}
}

// flaggedError wraps a flag.FlagSet parse failure whose diagnostics the flag
// package already wrote to the flag set output, so Run maps it to ExitUsage
// without printing a duplicate.
type flaggedError struct{ err error }

func (e *flaggedError) Error() string { return e.err.Error() }
func (e *flaggedError) Unwrap() error { return e.err }

// Run dispatches args to one subcommand and returns the process exit code:
// 0 on success (including help and -h), 2 on usage errors, 1 on validation or
// publishing failures.
func (a *App) Run(ctx context.Context, args []string) int {
	if len(args) == 0 {
		a.printCommandUsage(a.Stderr)
		return ExitUsage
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
		a.printCommandUsage(a.Stdout)
		return ExitSuccess
	default:
		fmt.Fprintf(a.Stderr, "configctl: unknown command %q\n", command)
		a.printCommandUsage(a.Stderr)
		return ExitUsage
	}
	if err == nil || errors.Is(err, flag.ErrHelp) {
		return ExitSuccess
	}
	var flagged *flaggedError
	if errors.As(err, &flagged) {
		return ExitUsage
	}
	fmt.Fprintf(a.Stderr, "configctl %s: %v\n", command, err)
	if errors.Is(err, errUsage) {
		return ExitUsage
	}
	return ExitFailure
}

// scopeOptions holds the four project scope dimensions shared by every
// command.
type scopeOptions struct {
	env     string
	cluster string
	company string
	project string
}

func scopeFlags(fs *flag.FlagSet, options *scopeOptions) {
	fs.StringVar(&options.env, "env", "", "environment dimension of the project scope")
	fs.StringVar(&options.cluster, "cluster", "", "cluster dimension of the project scope")
	fs.StringVar(&options.company, "company", "", "company dimension of the project scope")
	fs.StringVar(&options.project, "project", "", "project dimension of the project scope")
}

func (o *scopeOptions) resolve() (v1.ProjectScope, error) {
	for _, dimension := range []struct{ flag, value string }{
		{"--env", o.env},
		{"--cluster", o.cluster},
		{"--company", o.company},
		{"--project", o.project},
	} {
		if dimension.value == "" {
			return v1.ProjectScope{}, usagef("%s is required", dimension.flag)
		}
	}
	scope := v1.ProjectScope{Env: o.env, Cluster: o.cluster, Company: o.company, Project: o.project}
	if err := scope.Validate(); err != nil {
		return v1.ProjectScope{}, usagef("%v", err)
	}
	return scope, nil
}

// sourceOptions adds the source repository root to the project scope flags.
type sourceOptions struct {
	scopeOptions
	root string
}

func sourceFlags(fs *flag.FlagSet) *sourceOptions {
	options := &sourceOptions{}
	fs.StringVar(&options.root, "root", "", "root of the configuration source repository")
	scopeFlags(fs, &options.scopeOptions)
	return options
}

func (o *sourceOptions) resolve() (string, v1.ProjectScope, error) {
	scope, err := o.scopeOptions.resolve()
	if err != nil {
		return "", v1.ProjectScope{}, err
	}
	if o.root == "" {
		return "", v1.ProjectScope{}, usagef("--root is required")
	}
	return o.root, scope, nil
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

func validateReleaseID(releaseID string) error {
	if releaseID == "" {
		return usagef("--release-id is required")
	}
	if err := v1.ValidateReleaseID(releaseID); err != nil {
		return usagef("--release-id %q is not a lowercase git object id", releaseID)
	}
	return nil
}

func rejectPositionalArgs(fs *flag.FlagSet) error {
	if fs.NArg() > 0 {
		return usagef("%s takes no positional arguments, got %q", fs.Name(), fs.Arg(0))
	}
	return nil
}

func usagef(format string, args ...any) error {
	return fmt.Errorf("%w: %s", errUsage, fmt.Sprintf(format, args...))
}

func (a *App) printCommandUsage(w io.Writer) {
	fmt.Fprintln(w, "usage: configctl <command> [flags]")
	fmt.Fprintln(w, "commands: validate, render, publish, rollback")
}

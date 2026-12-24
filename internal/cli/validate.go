package cli

import (
	"context"
	"flag"
	"fmt"

	"github.com/CXeon/configctl/internal/compiler"
	"github.com/CXeon/configctl/protocol/v1"
)

// runValidate scans, compiles and schema-validates the source project
// without ever contacting etcd, then reports only the number of compiled
// targets.
func (a *App) runValidate(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("validate", flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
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
	fmt.Fprintf(a.Stdout, "validated %d targets\n", len(compiled.Configs))
	return nil
}

// runRender runs the same compile steps as validate, selects one exact
// target and writes only its redacted YAML rendering.
func (a *App) runRender(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("render", flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	source := sourceFlags(fs)
	timeout := timeoutFlag(fs)
	var service, color, namespace string
	fs.StringVar(&service, "service", "", "service of the rendered target")
	fs.StringVar(&color, "color", v1.DefaultColor, "color of the rendered target")
	fs.StringVar(&namespace, "namespace", v1.DefaultNamespace, "namespace of the rendered target")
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
	target := compiler.Target{Service: service, Color: color, Namespace: namespace}
	effective, ok := compiled.Config(target)
	if !ok {
		return fmt.Errorf("target service %q color %q namespace %q is not declared by the source tree",
			target.Service, target.Color, target.Namespace)
	}
	rendered, err := compiler.RenderRedactedYAML(effective)
	if err != nil {
		return err
	}
	_, err = a.Stdout.Write(rendered)
	return err
}

// compileSource scans, compiles and schema-validates the source project.
// Every command except rollback runs these steps before doing its own work,
// so an invalid tree fails before any etcd connection is opened.
func (a *App) compileSource(ctx context.Context, root string, scope v1.ProjectScope) (*compiler.CompiledProject, error) {
	source, err := compiler.Scan(root, scope)
	if err != nil {
		return nil, err
	}
	compiled, err := compiler.Compile(ctx, source, a.Decryptor)
	if err != nil {
		return nil, err
	}
	if err := compiler.ValidateSchemas(source, compiled); err != nil {
		return nil, err
	}
	return compiled, nil
}

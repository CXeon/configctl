package compiler

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestValidateSchemasChecksEveryColor(t *testing.T) {
	project := scanFixture(t, map[string]string{
		"user/clear/application.yaml": "server:\n  port: 8081\n",
		"user/blue/application.yaml":  "server:\n  port: 0\n",
		"user/clear/application.schema.json": `{
		  "$schema":"https://json-schema.org/draft/2020-12/schema",
		  "type":"object",
		  "properties":{"server":{"type":"object","properties":{"port":{"type":"integer","minimum":1}},"required":["port"]}},
		  "required":["server"]
		}`,
	})
	compiled, err := Compile(context.Background(), project, rejectSecrets{})
	require.NoError(t, err)
	err = ValidateSchemas(project, compiled)
	require.ErrorIs(t, err, ErrSchemaValidation)
	require.Contains(t, err.Error(), "user/blue/application")
}

func TestValidateSchemasAllowsMissingOptionalSchema(t *testing.T) {
	project := scanFixture(t, map[string]string{"user/clear/application.yaml": "server:\n  port: 8081\n"})
	compiled, err := Compile(context.Background(), project, rejectSecrets{})
	require.NoError(t, err)
	require.NoError(t, ValidateSchemas(project, compiled))
}

func TestValidateSchemasErrorDoesNotLeakInstanceValue(t *testing.T) {
	project := scanFixture(t, map[string]string{
		"user/clear/application.yaml":        "token: actual-secret\n",
		"user/clear/application.schema.json": `{"type":"object","properties":{"token":{"type":"integer"}}}`,
	})
	compiled, err := Compile(context.Background(), project, rejectSecrets{})
	require.NoError(t, err)
	err = ValidateSchemas(project, compiled)
	require.ErrorIs(t, err, ErrSchemaValidation)
	require.NotContains(t, err.Error(), "actual-secret")
}

func TestValidateSchemasFollowsLocalRefInsideProject(t *testing.T) {
	project := scanFixture(t, map[string]string{
		"user/clear/application.yaml":        "server:\n  port: 8081\n",
		"user/blue/application.yaml":         "server:\n  port: 0\n",
		"user/clear/application.schema.json": `{"$ref":"port.schema.json"}`,
		"user/clear/port.schema.json":        `{"type":"object","properties":{"server":{"type":"object","properties":{"port":{"type":"integer","minimum":1}},"required":["port"]}},"required":["server"]}`,
	})
	compiled, err := Compile(context.Background(), project, rejectSecrets{})
	require.NoError(t, err)
	err = ValidateSchemas(project, compiled)
	require.ErrorIs(t, err, ErrSchemaValidation)
	require.Contains(t, err.Error(), "user/blue/application")
	require.Contains(t, err.Error(), "minimum")
}

func TestValidateSchemasRejectsRemoteRef(t *testing.T) {
	project := scanFixture(t, map[string]string{
		"user/clear/application.yaml":        "server:\n  port: 8081\n",
		"user/clear/application.schema.json": `{"$ref":"https://example.com/shared.json"}`,
	})
	compiled, err := Compile(context.Background(), project, rejectSecrets{})
	require.NoError(t, err)
	err = ValidateSchemas(project, compiled)
	require.ErrorIs(t, err, ErrSchemaValidation)
	require.Contains(t, err.Error(), "https://example.com/shared.json")
}

func TestValidateSchemasRejectsLocalRefEscapingProjectRoot(t *testing.T) {
	root := writeProjectTree(t, map[string]string{
		"user/clear/application.yaml":        "server:\n  port: 8081\n",
		"user/clear/application.schema.json": `{"$ref":"../../../outside.schema.json"}`,
	})
	outside := filepath.Join(filepath.Dir(root), "outside.schema.json")
	require.NoError(t, os.WriteFile(outside, []byte(`{"type":"object"}`), 0o600))
	project, err := Scan(root, testProjectScope())
	require.NoError(t, err)
	compiled, err := Compile(context.Background(), project, rejectSecrets{})
	require.NoError(t, err)
	err = ValidateSchemas(project, compiled)
	require.ErrorIs(t, err, ErrSchemaValidation)
	require.Contains(t, err.Error(), "escapes the project root")
}

func TestValidateSchemasWorksWithRelativeProjectRootAndLocalRef(t *testing.T) {
	root := writeProjectTree(t, map[string]string{
		"user/clear/application.yaml":        "server:\n  port: 8081\n",
		"user/clear/application.schema.json": `{"$ref":"port.schema.json"}`,
		"user/clear/port.schema.json":        `{"type":"object","properties":{"server":{"type":"object","properties":{"port":{"type":"integer","minimum":1}},"required":["port"]}},"required":["server"]}`,
	})
	cwd, err := os.Getwd()
	require.NoError(t, err)
	relRoot, err := filepath.Rel(cwd, root)
	require.NoError(t, err)
	require.False(t, filepath.IsAbs(relRoot))

	project, err := Scan(relRoot, testProjectScope())
	require.NoError(t, err)
	compiled, err := Compile(context.Background(), project, rejectSecrets{})
	require.NoError(t, err)
	require.NoError(t, ValidateSchemas(project, compiled))
}

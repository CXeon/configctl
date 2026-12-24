package configcompiler

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/CXeon/configctl/internal/configdist"
	"github.com/stretchr/testify/require"
)

// writeProjectTree 在 t.TempDir() 下创建唯一的项目根目录，只创建测试数据
// 明确指定的父目录，以 0600 权限写入文件，并拒绝绝对路径或包含父目录
// 穿越的测试路径。
func writeProjectTree(t *testing.T, files map[string]string) string {
	t.Helper()
	root := filepath.Join(t.TempDir(), "account")
	for name, content := range files {
		if filepath.IsAbs(name) {
			t.Fatalf("test path %q must be relative", name)
		}
		for _, segment := range strings.Split(filepath.ToSlash(name), "/") {
			if segment == ".." {
				t.Fatalf("test path %q must not traverse parent directories", name)
			}
		}
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("create parent directories for %q: %v", name, err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatalf("write %q: %v", name, err)
		}
	}
	return root
}

// testProjectScope 返回编译器测试统一使用的 prod/china/acme/account 作用域。
func testProjectScope() configdist.ProjectScope {
	return configdist.ProjectScope{Env: "prod", Cluster: "china", Company: "acme", Project: "account"}
}

func TestScanDiscoversServicesColorsAndNamespaceUnion(t *testing.T) {
	root := writeProjectTree(t, map[string]string{
		"_project/clear/application.yaml":          "log:\n  level: info\n",
		"_project/clear/feature-flags.yaml":        "feature:\n  shared: true\n",
		"user/clear/application.yaml":              "server:\n  port: 8081\n",
		"user/clear/application.secrets.sops.yaml": "encrypted fixture\n",
		"user/blue/feature-flags.yaml":             "feature:\n  newProfile: true\n",
		"file/clear/application.yaml":              "{}\n",
	})
	project, err := Scan(root, configdist.ProjectScope{Env: "prod", Cluster: "china", Company: "acme", Project: "account"})
	require.NoError(t, err)
	// The secrets fragment must join the application namespace instead of
	// declaring a spurious namespace such as application.secrets.sops, so the
	// expected target set is unchanged by the secret file.
	require.Equal(t, []Target{
		{Service: "file", Color: "clear", Namespace: "application"},
		{Service: "file", Color: "clear", Namespace: "feature-flags"},
		{Service: "user", Color: "blue", Namespace: "application"},
		{Service: "user", Color: "blue", Namespace: "feature-flags"},
		{Service: "user", Color: "clear", Namespace: "application"},
		{Service: "user", Color: "clear", Namespace: "feature-flags"},
	}, project.Targets())
	layer := project.Services["user"].Colors["clear"]["application"]
	require.Equal(t, filepath.Join(root, "user", "clear", "application.yaml"), layer.PlainPath)
	require.Equal(t, filepath.Join(root, "user", "clear", "application.secrets.sops.yaml"), layer.SecretPath)
}

func TestScanAcceptsEmptyApplicationAsColorMarker(t *testing.T) {
	root := writeProjectTree(t, map[string]string{
		"user/clear/application.yaml": "{}\n",
		"user/blue/application.yaml":  "{}\n",
	})
	project, err := Scan(root, testProjectScope())
	require.NoError(t, err)
	require.Contains(t, project.Targets(), Target{Service: "user", Color: "blue", Namespace: "application"})
}

func TestScanRejectsMissingClearApplication(t *testing.T) {
	root := writeProjectTree(t, map[string]string{
		"user/blue/application.yaml": "{}\n",
	})
	_, err := Scan(root, testProjectScope())
	require.ErrorIs(t, err, ErrInvalidSourceTree)
	require.Contains(t, err.Error(), "user/clear/application.yaml")
}

func TestScanRejectsProjectBlueDirectory(t *testing.T) {
	root := writeProjectTree(t, map[string]string{
		"_project/blue/application.yaml": "{}\n",
	})
	_, err := Scan(root, testProjectScope())
	require.ErrorIs(t, err, ErrInvalidSourceTree)
	require.Contains(t, err.Error(), "_project/blue")
}

func TestScanRejectsUnknownFilesAndSymlinks(t *testing.T) {
	t.Run("unknown file", func(t *testing.T) {
		root := writeProjectTree(t, map[string]string{
			"user/clear/application.yaml": "{}\n",
			"user/clear/notes.txt":        "stray\n",
		})
		_, err := Scan(root, testProjectScope())
		require.ErrorIs(t, err, ErrInvalidSourceTree)
		require.Contains(t, err.Error(), "user/clear/notes.txt")
	})
	t.Run("symlinked file", func(t *testing.T) {
		root := writeProjectTree(t, map[string]string{
			"user/clear/application.yaml": "{}\n",
		})
		outside := filepath.Join(filepath.Dir(root), "outside.yaml")
		require.NoError(t, os.WriteFile(outside, []byte("{}\n"), 0o600))
		require.NoError(t, os.Symlink(outside, filepath.Join(root, "user", "clear", "linked.yaml")))
		_, err := Scan(root, testProjectScope())
		require.ErrorIs(t, err, ErrInvalidSourceTree)
		require.Contains(t, err.Error(), "user/clear/linked.yaml")
	})
	t.Run("symlinked service directory", func(t *testing.T) {
		root := writeProjectTree(t, map[string]string{
			"user/clear/application.yaml": "{}\n",
		})
		require.NoError(t, os.Symlink(
			filepath.Join(root, "user"),
			filepath.Join(root, "ghost"),
		))
		_, err := Scan(root, testProjectScope())
		require.ErrorIs(t, err, ErrInvalidSourceTree)
		require.Contains(t, err.Error(), "ghost")
	})
}

func TestScanRejectsSchemaOutsideServiceClear(t *testing.T) {
	root := writeProjectTree(t, map[string]string{
		"user/clear/application.yaml":       "{}\n",
		"user/blue/application.yaml":        "{}\n",
		"user/blue/application.schema.json": "{}\n",
	})
	_, err := Scan(root, testProjectScope())
	require.ErrorIs(t, err, ErrInvalidSourceTree)
	require.Contains(t, err.Error(), "user/blue/application.schema.json")
}

func TestScanRejectsSecretFileWithoutMatchingNamespaceName(t *testing.T) {
	root := writeProjectTree(t, map[string]string{
		"user/clear/application.yaml":           "{}\n",
		"user/clear/-billing.secrets.sops.yaml": "encrypted\n",
	})
	_, err := Scan(root, testProjectScope())
	require.ErrorIs(t, err, ErrInvalidSourceTree)
	require.Contains(t, err.Error(), "user/clear/-billing.secrets.sops.yaml")
}

func TestScanRejectsInvalidScopeOrNoServices(t *testing.T) {
	t.Run("invalid scope", func(t *testing.T) {
		root := writeProjectTree(t, map[string]string{
			"user/clear/application.yaml": "{}\n",
		})
		badScope := testProjectScope()
		badScope.Env = "../bad"
		_, err := Scan(root, badScope)
		require.ErrorIs(t, err, ErrInvalidSourceTree)
		require.ErrorIs(t, err, configdist.ErrInvalidScope)
	})
	t.Run("no services declared", func(t *testing.T) {
		root := writeProjectTree(t, map[string]string{
			"_project/clear/application.yaml": "log:\n  level: info\n",
		})
		_, err := Scan(root, testProjectScope())
		require.ErrorIs(t, err, ErrInvalidSourceTree)
		require.Contains(t, err.Error(), "no services")
	})
}

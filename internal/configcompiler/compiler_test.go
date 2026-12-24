package configcompiler

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/CXeon/configctl/internal/configdist"
	"github.com/stretchr/testify/require"
)

// rejectSecrets 拒绝任何解密请求，供不应触达密钥行为的编译测试使用。
type rejectSecrets struct{}

func (rejectSecrets) Decrypt(context.Context, string) ([]byte, error) {
	return nil, errors.New("rejectSecrets: unexpected decrypt call")
}

// staticDecryptor 把固定内容作为解密结果返回，模拟内存中的 SOPS 解密。
type staticDecryptor struct {
	content []byte
}

func (d staticDecryptor) Decrypt(context.Context, string) ([]byte, error) {
	return append([]byte(nil), d.content...), nil
}

// scanFixture 组合 writeProjectTree、testProjectScope 和 Scan；扫描失败立即
// 终止测试。
func scanFixture(t *testing.T, files map[string]string) *SourceProject {
	t.Helper()
	project, err := Scan(writeProjectTree(t, files), testProjectScope())
	if err != nil {
		t.Fatalf("scan fixture: %v", err)
	}
	return project
}

func TestCompileMergesMapsAndReplacesScalarsAndArrays(t *testing.T) {
	project := scanFixture(t, map[string]string{
		"_project/clear/application.yaml": "http:\n  timeout: 3s\n  origins: [admin, web]\nlog:\n  level: info\n",
		"user/clear/application.yaml":     "http:\n  timeout: 5s\n  origins: [user]\n",
		"user/blue/application.yaml":      "feature:\n  newProfile: true\n",
	})
	compiled, err := Compile(context.Background(), project, rejectSecrets{})
	require.NoError(t, err)
	userBlue, ok := compiled.Config(Target{Service: "user", Color: "blue", Namespace: "application"})
	require.True(t, ok)
	require.JSONEq(t, `{"feature":{"newProfile":true},"http":{"origins":["user"],"timeout":"5s"},"log":{"level":"info"}}`, string(userBlue.Payload))
}

func TestCompileRejectsCrossLayerTypeChange(t *testing.T) {
	project := scanFixture(t, map[string]string{
		"_project/clear/application.yaml": "http:\n  timeout: 3s\n",
		"user/clear/application.yaml":     "http: disabled\n",
	})
	_, err := Compile(context.Background(), project, rejectSecrets{})
	require.ErrorIs(t, err, ErrTypeConflict)
}

func TestCompileRejectsPlainSecretLeafCollisionInOneLayer(t *testing.T) {
	project := scanFixture(t, map[string]string{
		"user/clear/application.yaml":              "database:\n  password: plain\n",
		"user/clear/application.secrets.sops.yaml": "encrypted fixture",
	})
	decryptor := staticDecryptor{content: []byte("database:\n  password: secret\n")}
	_, err := Compile(context.Background(), project, decryptor)
	require.ErrorIs(t, err, ErrSecretCollision)
}

func TestCompileInvalidSecretYAMLDoesNotLeakDecryptedContent(t *testing.T) {
	project := scanFixture(t, map[string]string{
		"user/clear/application.yaml":              "{}\n",
		"user/clear/application.secrets.sops.yaml": "encrypted fixture",
	})
	decryptor := staticDecryptor{content: []byte("password: actual-secret\nbroken: [")}
	_, err := Compile(context.Background(), project, decryptor)
	require.ErrorIs(t, err, ErrInvalidYAML)
	require.NotContains(t, err.Error(), "actual-secret")
}

func TestCompileRejectsDuplicateYAMLKeys(t *testing.T) {
	project := scanFixture(t, map[string]string{
		"_project/clear/application.yaml": "http:\n  timeout: 3s\n",
		"user/clear/application.yaml":     "http:\n  timeout: 3s\n  timeout: 5s\n",
	})
	_, err := Compile(context.Background(), project, rejectSecrets{})
	require.ErrorIs(t, err, ErrInvalidYAML)
	require.NotContains(t, err.Error(), "timeout")
}

func TestCompileSensitivePathsUnionAcrossLayersWithRFC6901Escaping(t *testing.T) {
	project := scanFixture(t, map[string]string{
		"_project/clear/application.yaml":          "database:\n  host: db.example.com\n",
		"user/clear/application.yaml":              "database:\n  pool: 10\n",
		"user/clear/application.secrets.sops.yaml": "encrypted fixture",
		"user/blue/application.secrets.sops.yaml":  "encrypted fixture",
	})
	decryptor := staticDecryptor{content: []byte(
		"database:\n  password: secret-value\ntls:\n  \"cert/key\": pem-data\n  \"cert~key\": pem-data\n")}
	compiled, err := Compile(context.Background(), project, decryptor)
	require.NoError(t, err)
	config, ok := compiled.Config(Target{Service: "user", Color: "blue", Namespace: "application"})
	require.True(t, ok)
	require.Equal(t, map[string]struct{}{
		"/database/password": {},
		"/tls/cert~1key":     {},
		"/tls/cert~0key":     {},
	}, config.SensitivePaths)
}

func TestCompileKeepsNullAsOrdinaryValue(t *testing.T) {
	project := scanFixture(t, map[string]string{
		"_project/clear/application.yaml": "log:\n  level: info\n  format: json\n",
		"user/clear/application.yaml":     "log:\n  level: null\n",
	})
	compiled, err := Compile(context.Background(), project, rejectSecrets{})
	require.NoError(t, err)
	config, ok := compiled.Config(Target{Service: "user", Color: "clear", Namespace: "application"})
	require.True(t, ok)
	require.JSONEq(t, `{"log":{"format":"json","level":null}}`, string(config.Payload))
}

func TestCompileIsDeterministicAndChecksumsPayloads(t *testing.T) {
	files := map[string]string{
		"_project/clear/application.yaml": "http:\n  timeout: 3s\n",
		"user/clear/application.yaml":     "http:\n  timeout: 5s\n",
		"user/blue/application.yaml":      "feature:\n  newProfile: true\n",
	}
	first, err := Compile(context.Background(), scanFixture(t, files), rejectSecrets{})
	require.NoError(t, err)
	second, err := Compile(context.Background(), scanFixture(t, files), rejectSecrets{})
	require.NoError(t, err)
	require.Equal(t, first.Configs, second.Configs)
	for _, config := range first.Configs {
		require.Equal(t, configdist.Checksum(config.Payload), config.SHA256)
	}
	_, ok := first.Config(Target{Service: "user", Color: "green", Namespace: "application"})
	require.False(t, ok)
}

func TestCompileDeepCopiesLayersAcrossTargets(t *testing.T) {
	project := scanFixture(t, map[string]string{
		"_project/clear/application.yaml": "http:\n  timeout: 3s\n  nested:\n    deep: true\n",
		"user/clear/application.yaml":     "server:\n  port: 8081\n",
		"user/blue/application.yaml":      "feature:\n  newProfile: true\n",
	})
	compiled, err := Compile(context.Background(), project, rejectSecrets{})
	require.NoError(t, err)
	blue, ok := compiled.Config(Target{Service: "user", Color: "blue", Namespace: "application"})
	require.True(t, ok)
	clear, ok := compiled.Config(Target{Service: "user", Color: "clear", Namespace: "application"})
	require.True(t, ok)
	blueHTTP := blue.Data["http"].(map[string]any)
	blueHTTP["timeout"] = "mutated"
	blueHTTP["nested"].(map[string]any)["deep"] = false
	clearHTTP := clear.Data["http"].(map[string]any)
	require.Equal(t, "3s", clearHTTP["timeout"])
	require.Equal(t, true, clearHTTP["nested"].(map[string]any)["deep"])
}

func TestCompileUnreadableSourceIsPublishError(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("files owned by root stay readable when tests run as root")
	}
	root := writeProjectTree(t, map[string]string{
		"_project/clear/application.yaml": "http:\n  timeout: 3s\n",
		"user/clear/application.yaml":     "server:\n  port: 8081\n",
	})
	plain := filepath.Join(root, "user", "clear", "application.yaml")
	require.NoError(t, os.Chmod(plain, 0o000))
	project, err := Scan(root, testProjectScope())
	require.NoError(t, err)
	_, err = Compile(context.Background(), project, rejectSecrets{})
	require.ErrorIs(t, err, ErrUnreadableSource)
}

func TestCompileRejectsMultiDocumentYAML(t *testing.T) {
	project := scanFixture(t, map[string]string{
		"user/clear/application.yaml": "server:\n  port: 8081\n---\nextra:\n  key: val\n",
	})
	_, err := Compile(context.Background(), project, rejectSecrets{})
	require.ErrorIs(t, err, ErrInvalidYAML)
	require.Contains(t, err.Error(), "multiple YAML documents")
}

func TestCompileRejectsPayloadExceedingMaxSize(t *testing.T) {
	bigValue := strings.Repeat("a", configdist.MaxPayloadBytes)
	project := scanFixture(t, map[string]string{
		"user/clear/application.yaml": "blob: " + bigValue + "\n",
	})
	_, err := Compile(context.Background(), project, rejectSecrets{})
	require.ErrorIs(t, err, ErrPayloadTooLarge)
}

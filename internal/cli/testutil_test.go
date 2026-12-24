package cli

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/CXeon/configctl/protocol/v1"
	"github.com/stretchr/testify/require"
	clientv3 "go.etcd.io/etcd/client/v3"
	"go.etcd.io/etcd/server/v3/embed"
)

const (
	releaseOne = "1111111111111111111111111111111111111111"
	releaseTwo = "2222222222222222222222222222222222222222"
)

var fixtureProjectScope = v1.ProjectScope{
	Env:     "prod",
	Cluster: "china",
	Company: "acme",
	Project: "account",
}

// stubDecryptor decrypts every secret fragment into one fixed document whose
// only secret leaf is the database password.
type stubDecryptor struct{}

func (stubDecryptor) Decrypt(ctx context.Context, path string) ([]byte, error) {
	return []byte("database:\n  password: actual-secret\n"), nil
}

func newTestApp(t *testing.T) *App {
	t.Helper()
	t.Setenv("ETCD_USERNAME", "")
	t.Setenv("ETCD_PASSWORD", "")
	return &App{
		Stdout:    &bytes.Buffer{},
		Stderr:    &bytes.Buffer{},
		Decryptor: stubDecryptor{},
		NewEtcdClient: func(options EtcdOptions) (*clientv3.Client, error) {
			t.Fatal("this command must not construct an etcd client")
			return nil, nil
		},
		ValidateEtcdEndpoint: loopbackEndpoint,
		Now:                  func() time.Time { return time.Unix(1700000000, 0).UTC() },
	}
}

func loopbackEndpoint(endpoint string) error {
	parsed, err := url.Parse(endpoint)
	if err != nil {
		return fmt.Errorf("endpoint %q is not a valid URL: %v", endpoint, err)
	}
	switch parsed.Hostname() {
	case "127.0.0.1", "::1", "localhost":
		return nil
	default:
		return fmt.Errorf("endpoint %q is not a loopback address", endpoint)
	}
}

func writeSourceTree(t *testing.T, files map[string]string) string {
	t.Helper()
	root := filepath.Join(t.TempDir(), "account")
	for name, content := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	}
	return root
}

func fixtureRoot(t *testing.T) string {
	t.Helper()
	return writeSourceTree(t, map[string]string{
		"_project/clear/application.yaml":          "log:\n  level: info\n",
		"user/clear/application.yaml":              "server:\n  port: 8081\n",
		"user/clear/application.secrets.sops.yaml": "encrypted fixture\n",
		"user/clear/application.schema.json":       "{\"type\": \"object\"}\n",
		"user/blue/application.yaml":               "server:\n  port: 8082\n",
	})
}

func publishingFixtureRoot(t *testing.T, version string) string {
	t.Helper()
	return writeSourceTree(t, map[string]string{
		"_project/clear/application.yaml":          "version: " + version + "\n",
		"user/clear/application.yaml":              "server:\n  port: 8081\n",
		"user/clear/application.secrets.sops.yaml": "encrypted fixture\n",
		"user/clear/application.schema.json":       "{\"type\": \"object\"}\n",
		"user/blue/application.yaml":               "feature:\n  profile: blue\n",
	})
}

func writePublishedVersion(t *testing.T, root, version string) {
	t.Helper()
	path := filepath.Join(root, "_project", "clear", "application.yaml")
	temp, err := os.CreateTemp(filepath.Dir(path), ".version-*.tmp")
	require.NoError(t, err)
	_, err = temp.WriteString("version: " + version + "\n")
	require.NoError(t, err)
	require.NoError(t, temp.Close())
	require.NoError(t, os.Rename(temp.Name(), path))
}

func newPublishingTestApp(t *testing.T) (*App, []string) {
	t.Helper()
	endpoints := startEmbeddedEtcd(t)
	app := newTestApp(t)
	app.NewEtcdClient = NewEtcdClient
	return app, endpoints
}

func publishArgs(root string, endpoints []string, releaseID string) []string {
	return []string{
		"publish",
		"--root", root,
		"--env", "prod",
		"--cluster", "china",
		"--company", "acme",
		"--project", "account",
		"--endpoints", strings.Join(endpoints, ","),
		"--release-id", releaseID,
	}
}

func rollbackArgs(endpoints []string, releaseID string) []string {
	return []string{
		"rollback",
		"--env", "prod",
		"--cluster", "china",
		"--company", "acme",
		"--project", "account",
		"--endpoints", strings.Join(endpoints, ","),
		"--release-id", releaseID,
	}
}

func newRawEtcdClient(t *testing.T, endpoints []string) *clientv3.Client {
	t.Helper()
	client, err := clientv3.New(clientv3.Config{
		Endpoints:   endpoints,
		DialTimeout: 5 * time.Second,
	})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, client.Close()) })
	return client
}

func readActiveEffectiveConfig(t *testing.T, client *clientv3.Client, service, color, namespace string) (string, map[string]any) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	activeKey, err := v1.ActiveKey(fixtureProjectScope)
	require.NoError(t, err)
	activeResp, err := client.Get(ctx, activeKey)
	require.NoError(t, err)
	require.Len(t, activeResp.Kvs, 1)
	releaseID := string(activeResp.Kvs[0].Value)

	cfgKey, err := v1.ConfigKey(v1.RuntimeScope{
		ProjectScope: fixtureProjectScope,
		Service:      service,
		Color:        color,
		Namespace:    namespace,
	}, releaseID)
	require.NoError(t, err)
	cfgResp, err := client.Get(ctx, cfgKey)
	require.NoError(t, err)
	require.Len(t, cfgResp.Kvs, 1)

	data, err := v1.DecodeObject(cfgResp.Kvs[0].Value)
	require.NoError(t, err)
	return releaseID, data
}

func outputString(t *testing.T, writer io.Writer) string {
	t.Helper()
	buffer, ok := writer.(*bytes.Buffer)
	require.True(t, ok, "writer %T is not a *bytes.Buffer", writer)
	return buffer.String()
}

func freeURL(t *testing.T) url.URL {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	address := listener.Addr().String()
	require.NoError(t, listener.Close())
	return url.URL{Scheme: "http", Host: address}
}

func startEmbeddedEtcd(t *testing.T) []string {
	t.Helper()

	clientURL := freeURL(t)
	peerURL := freeURL(t)
	cfg := embed.NewConfig()
	cfg.Dir = t.TempDir()
	cfg.Logger = "zap"
	cfg.LogLevel = "error"
	cfg.ListenClientUrls = []url.URL{clientURL}
	cfg.AdvertiseClientUrls = []url.URL{clientURL}
	cfg.ListenPeerUrls = []url.URL{peerURL}
	cfg.AdvertisePeerUrls = []url.URL{peerURL}
	cfg.InitialCluster = cfg.InitialClusterFromName(cfg.Name)

	server, err := embed.StartEtcd(cfg)
	require.NoError(t, err)
	select {
	case <-server.Server.ReadyNotify():
	case <-time.After(10 * time.Second):
		server.Close()
		t.Fatal("embedded etcd did not become ready")
	}
	t.Cleanup(server.Close)
	return []string{clientURL.String()}
}

package main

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

	"github.com/CXeon/configctl/internal/configdist"
	"github.com/stretchr/testify/require"
	clientv3 "go.etcd.io/etcd/client/v3"
	"go.etcd.io/etcd/server/v3/embed"
)

const (
	releaseOne = "1111111111111111111111111111111111111111"
	releaseTwo = "2222222222222222222222222222222222222222"
)

var fixtureProjectScope = configdist.ProjectScope{
	Env:     "prod",
	Cluster: "china",
	Company: "acme",
	Project: "account",
}

// stubDecryptor decrypts every secret fragment into one fixed document whose
// only secret leaf is the database password. The plaintext value must never
// appear in captured command output, which the render and publish tests
// assert.
type stubDecryptor struct{}

// Decrypt implements configcompiler.Decryptor.
func (stubDecryptor) Decrypt(ctx context.Context, path string) ([]byte, error) {
	return []byte("database:\n  password: actual-secret\n"), nil
}

// newTestApplication returns an application whose stdout and stderr are
// captured in buffers, whose decryptor and clock are pinned, and whose etcd
// constructor fails the test when a command unexpectedly connects to etcd.
// The endpoint validator admits only loopback hosts, mirroring the production
// https-only policy except for the loopback exemption the embedded test
// servers need.
func newTestApplication(t *testing.T) *application {
	t.Helper()
	// Neutralize credentials a developer shell may export so the command
	// paths under test never pick up ambient authentication.
	t.Setenv("ETCD_USERNAME", "")
	t.Setenv("ETCD_PASSWORD", "")
	return &application{
		stdout:    &bytes.Buffer{},
		stderr:    &bytes.Buffer{},
		decryptor: stubDecryptor{},
		newEtcdClient: func(options etcdOptions) (*clientv3.Client, error) {
			t.Fatal("this command must not construct an etcd client")
			return nil, nil
		},
		validateEtcdEndpoint: loopbackEndpoint,
		now:                  func() time.Time { return time.Unix(1700000000, 0).UTC() },
	}
}

// loopbackEndpoint admits only endpoints whose host is a loopback address.
// The embedded etcd servers of the e2e tests serve plaintext HTTP on
// 127.0.0.1; every other host keeps the production rejection, so the tests
// exercise a validator with real accept and reject outcomes.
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

// writeSourceTree writes files below a fresh t.TempDir project root,
// creating only the parent directories the fixture declares and writing file
// contents with 0600 permissions.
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

// fixtureRoot returns a source tree whose user service declares plain clear
// and blue documents plus one secret fragment that the stub decryptor turns
// into actual-secret. The clear application namespace also carries a trivial
// JSON schema so every command exercises schema validation.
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

// publishingFixtureRoot returns the end-to-end source tree whose project-wide
// clear document pins the version value written into the published release.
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

// writePublishedVersion atomically replaces only the plain version document
// of the publishing fixture: the replacement is written to a temporary file
// in the same directory and renamed over the target, so a concurrent scan
// observes either the old or the new document, never a partial one.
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

// newPublishingTestApplication boots an isolated embedded etcd and returns an
// application wired to the production etcd client constructor. Its explicitly
// injected endpoint validator admits the loopback plaintext endpoints of the
// embedded server, and the server shuts down with the test.
func newPublishingTestApplication(t *testing.T) (*application, []string) {
	t.Helper()
	endpoints := startEmbeddedEtcd(t)
	application := newTestApplication(t)
	application.newEtcdClient = newEtcdClient
	return application, endpoints
}

// publishArgs assembles a complete publish invocation carrying the fixture
// project scope.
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

// rollbackArgs assembles a complete rollback invocation carrying the fixture
// project scope.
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

// newRawEtcdClient opens a direct etcd client for inspecting published
// protocol keys in embedded etcd.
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

// readActiveEffectiveConfig follows the etcd v1 distribution protocol:
// read active release id, then fetch and decode the requested runtime scope's
// effective configuration object.
func readActiveEffectiveConfig(t *testing.T, client *clientv3.Client, service, color, namespace string) (string, map[string]any) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	activeKey, err := configdist.ActiveKey(fixtureProjectScope)
	require.NoError(t, err)
	activeResp, err := client.Get(ctx, activeKey)
	require.NoError(t, err)
	require.Len(t, activeResp.Kvs, 1)
	releaseID := string(activeResp.Kvs[0].Value)

	cfgKey, err := configdist.ConfigKey(configdist.RuntimeScope{
		ProjectScope: fixtureProjectScope,
		Service:      service,
		Color:        color,
		Namespace:    namespace,
	}, releaseID)
	require.NoError(t, err)
	cfgResp, err := client.Get(ctx, cfgKey)
	require.NoError(t, err)
	require.Len(t, cfgResp.Kvs, 1)

	data, err := configdist.DecodeObject(cfgResp.Kvs[0].Value)
	require.NoError(t, err)
	return releaseID, data
}

// outputString asserts that writer is the capturing buffer and returns its
// text.
func outputString(t *testing.T, writer io.Writer) string {
	t.Helper()
	buffer, ok := writer.(*bytes.Buffer)
	require.True(t, ok, "writer %T is not a *bytes.Buffer", writer)
	return buffer.String()
}

// freeURL reserves an isolated loopback listen address for an embedded etcd
// listener.
func freeURL(t *testing.T) url.URL {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	address := listener.Addr().String()
	require.NoError(t, listener.Close())
	return url.URL{Scheme: "http", Host: address}
}

// startEmbeddedEtcd boots a single-node embedded etcd bound to isolated
// loopback ports and registers its shutdown with t. It returns the client
// endpoints.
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

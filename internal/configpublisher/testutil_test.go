package configpublisher

import (
	"context"
	"encoding/json"
	"net"
	"net/url"
	"testing"
	"time"

	"github.com/CXeon/configctl/internal/configcompiler"
	"github.com/CXeon/configctl/internal/configdist"
	"github.com/stretchr/testify/require"
	clientv3 "go.etcd.io/etcd/client/v3"
	"go.etcd.io/etcd/server/v3/embed"
)

const (
	releaseOne   = "1111111111111111111111111111111111111111"
	releaseTwo   = "2222222222222222222222222222222222222222"
	releaseThree = "3333333333333333333333333333333333333333"
)

// fixtureScope is the project scope every fixture compiles into.
var fixtureScope = configdist.ProjectScope{
	Env:     "prod",
	Cluster: "china",
	Company: "acme",
	Project: "account",
}

// freeURL reserves an isolated loopback listen address for an embedded etcd
// listener. The tiny close/bind race is inherited from the registry/etcd test
// pattern this helper reuses.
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

// newTestClient opens an etcd client against endpoints and closes it via t.
func newTestClient(t *testing.T, endpoints []string) *clientv3.Client {
	t.Helper()
	client, err := clientv3.New(clientv3.Config{
		Endpoints:   endpoints,
		DialTimeout: 5 * time.Second,
	})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, client.Close()) })
	return client
}

// newEmbeddedEtcdClient boots an isolated embedded etcd and returns one client
// connected to it.
func newEmbeddedEtcdClient(t *testing.T) *clientv3.Client {
	t.Helper()
	return newTestClient(t, startEmbeddedEtcd(t))
}

// compiledProjectWith encodes each data document deterministically so the
// fixture payloads and checksums always match, exactly like configcompiler.
// Compile output.
func compiledProjectWith(t *testing.T, scope configdist.ProjectScope, targets []configcompiler.Target, data []map[string]any) *configcompiler.CompiledProject {
	t.Helper()
	require.Len(t, data, len(targets))
	compiled := &configcompiler.CompiledProject{Scope: scope}
	for index, target := range targets {
		payload, err := configdist.Encode(data[index])
		require.NoError(t, err)
		compiled.Configs = append(compiled.Configs, configcompiler.EffectiveConfig{
			Target:  target,
			Data:    data[index],
			Payload: payload,
			SHA256:  configdist.Checksum(payload),
		})
	}
	return compiled
}

// compiledProjectFixture returns two deterministic targets for fixtureScope.
func compiledProjectFixture(t *testing.T) *configcompiler.CompiledProject {
	t.Helper()
	return compiledProjectWith(t, fixtureScope,
		[]configcompiler.Target{
			{Service: "user", Color: "clear", Namespace: "application"},
			{Service: "user", Color: "blue", Namespace: "application"},
		},
		[]map[string]any{
			{"secret": "fixture-clear-secret", "server": map[string]any{"port": float64(8081)}},
			{"secret": "fixture-blue-secret", "server": map[string]any{"port": float64(8082)}},
		})
}

// reencodeConfig recomputes the payload and checksum of one effective config
// from its data, keeping the fixture locally consistent after a mutation.
func reencodeConfig(t *testing.T, config *configcompiler.EffectiveConfig) {
	t.Helper()
	payload, err := configdist.Encode(config.Data)
	require.NoError(t, err)
	config.Payload = payload
	config.SHA256 = configdist.Checksum(payload)
}

// getValue returns the single value stored at key and fails when the key holds
// any other number of values.
func getValue(t *testing.T, client *clientv3.Client, key string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	resp, err := client.Get(ctx, key)
	require.NoError(t, err)
	require.Len(t, resp.Kvs, 1, "key %s must hold exactly one value", key)
	return string(resp.Kvs[0].Value)
}

// requireMissing fails when key holds any value.
func requireMissing(t *testing.T, client *clientv3.Client, key string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	resp, err := client.Get(ctx, key)
	require.NoError(t, err)
	require.Empty(t, resp.Kvs, "key %s must hold no value", key)
}

// activeKey returns the project-level active key of scope.
func activeKey(t *testing.T, scope configdist.ProjectScope) string {
	t.Helper()
	key, err := configdist.ActiveKey(scope)
	require.NoError(t, err)
	return key
}

// configKey returns the release key of one manifest entry.
func configKey(t *testing.T, scope configdist.ProjectScope, releaseID string, entry configdist.ManifestEntry) string {
	t.Helper()
	key, err := configdist.ConfigKey(configdist.RuntimeScope{
		ProjectScope: scope,
		Service:      entry.Service,
		Color:        entry.Color,
		Namespace:    entry.Namespace,
	}, releaseID)
	require.NoError(t, err)
	return key
}

// getManifest reads and decodes the manifest of one release through the
// configdist object decoder.
func getManifest(t *testing.T, client *clientv3.Client, scope configdist.ProjectScope, releaseID string) configdist.Manifest {
	t.Helper()
	key, err := configdist.ManifestKey(scope, releaseID)
	require.NoError(t, err)
	payload := []byte(getValue(t, client, key))
	if _, err := configdist.DecodeObject(payload); err != nil {
		t.Fatalf("manifest of release %s is not a JSON object: %v", releaseID, err)
	}
	var manifest configdist.Manifest
	require.NoError(t, json.Unmarshal(payload, &manifest))
	return manifest
}

// activateFixture writes only the active key of the explicitly passed scope.
func activateFixture(t *testing.T, client *clientv3.Client, scope configdist.ProjectScope, releaseID string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := client.Put(ctx, activeKey(t, scope), releaseID)
	require.NoError(t, err)
}

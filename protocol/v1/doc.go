// Package v1 defines the v1 etcd configuration distribution protocol shared
// between configctl publishers and runtime configuration clients.
//
// This package intentionally depends only on the Go standard library so
// runtime SDKs in other repositories may import it directly without pulling
// in compiler, YAML, JSON Schema, or etcd client dependencies.
//
// Wire layout under RootPrefix ("/configctl/v1"):
//
//	/configctl/v1/{env}/{cluster}/{company}/{project}/active
//	/configctl/v1/{env}/{cluster}/{company}/{project}/releases/{release-id}/manifest
//	/configctl/v1/{env}/{cluster}/{company}/{project}/releases/{release-id}/{service}/{color}/{namespace}
//
// Compatibility policy:
//   - Within v1, all changes must remain wire-compatible for existing readers
//     and publishers.
//   - Any breaking keyspace, manifest, or payload contract change must be
//     introduced under a new protocol package (e.g. protocol/v2 with prefix
//     "/configctl/v2") so v1 and v2 can coexist during migration.
package v1

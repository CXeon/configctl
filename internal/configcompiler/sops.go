package configcompiler

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os/exec"
)

// SOPSDecryptor decrypts one SOPS fragment by running the sops binary with
// `decrypt --input-type yaml --output-type yaml <path>`. The child inherits
// the caller environment, so SOPS_AGE_KEY, SOPS_AGE_KEY_FILE and future KMS
// credentials work without package-level handling. Plaintext stays in memory:
// it is captured from stdout and never written to logs or published
// artifacts, and returned errors carry neither stdout nor stderr.
type SOPSDecryptor struct {
	Binary string
}

// Decrypt runs the sops binary and returns the decrypted document bytes. An
// empty Binary runs "sops" from PATH. A failed run wraps the process error
// (typically *exec.ExitError) with the fragment path; sops stderr is
// discarded because it may echo sensitive content.
func (d SOPSDecryptor) Decrypt(ctx context.Context, path string) ([]byte, error) {
	binary := d.Binary
	if binary == "" {
		binary = "sops"
	}
	command := exec.CommandContext(ctx, binary, "decrypt", "--input-type", "yaml", "--output-type", "yaml", path)
	var stdout bytes.Buffer
	command.Stdout = &stdout
	command.Stderr = io.Discard
	if err := command.Run(); err != nil {
		return nil, fmt.Errorf("decrypt sops file %q: %w", path, err)
	}
	if stdout.Len() == 0 {
		return nil, fmt.Errorf("decrypt sops file %q: empty output", path)
	}
	return bytes.Clone(stdout.Bytes()), nil
}

var _ Decryptor = SOPSDecryptor{}

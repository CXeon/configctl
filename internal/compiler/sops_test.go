package compiler

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// helperSecretPath 是解密器测试传给 Decrypt 的片段路径，辅助进程据此断言
// 收到的命令行严格一致。该文件无需真实存在：辅助进程只校验参数。
const helperSecretPath = "/repo/user/clear/application.secrets.sops.yaml"

// 辅助进程模式标记与配置。helperSOPSBinary / failingHelperSOPSBinary 及附加
// 测试经 t.Setenv 设置，包装脚本重入测试二进制后由 TestSOPSHelperProcess
// 读取，使测试不依赖本机安装 sops。
const (
	helperModeEnv = "CONFIGCTL_TEST_SOPS_HELPER_MODE"
	// helperModeEmit 把测试明文写入 stdout 并以 0 退出。
	helperModeEmit = "emit"
	// helperModeLeak 把禁止值写入 stderr 并以非 0 退出。
	helperModeLeak = "leak"
	// helperModeProbe 输出继承到的探测环境变量；未继承时报错退出。
	helperModeProbe = "probe"
	// helperModeEmpty 以 0 退出但不写 stdout。
	helperModeEmpty = "empty"
	helperProbeEnv  = "CONFIGCTL_TEST_SOPS_HELPER_PROBE"
	helperTextEnv   = "CONFIGCTL_TEST_SOPS_HELPER_TEXT"
)

// helperSOPSBinary 返回模拟 sops 解密成功的包装脚本路径。
func helperSOPSBinary(t *testing.T) string {
	t.Helper()
	t.Setenv(helperModeEnv, helperModeEmit)
	return writeSOPSHelperScript(t)
}

// failingHelperSOPSBinary 返回模拟 sops 失败的包装脚本路径：失败时把
// forbidden 写入 stderr，用于验证生产错误不携带 stderr 内容。
func failingHelperSOPSBinary(t *testing.T, forbidden string) string {
	t.Helper()
	t.Setenv(helperModeEnv, helperModeLeak)
	t.Setenv(helperTextEnv, forbidden)
	return writeSOPSHelperScript(t)
}

// writeSOPSHelperScript 在 t.TempDir() 下写入 0755 可执行包装脚本。脚本以
// 当前测试二进制重入 TestSOPSHelperProcess 并透传全部参数，从而继承
// t.Setenv 设置的模式标记。
func writeSOPSHelperScript(t *testing.T) string {
	t.Helper()
	script := filepath.Join(t.TempDir(), "sops-helper.sh")
	content := fmt.Sprintf("#!/bin/sh\nexec %s -test.run=^TestSOPSHelperProcess$ -- \"$@\"\n", shellQuote(os.Args[0]))
	if err := os.WriteFile(script, []byte(content), 0o755); err != nil {
		t.Fatalf("write sops helper script: %v", err)
	}
	return script
}

// shellQuote 把 word 编码为 /bin/sh 的单引号字面量。
func shellQuote(word string) string {
	return "'" + strings.ReplaceAll(word, "'", `'\''`) + "'"
}

// TestSOPSHelperProcess 在辅助进程模式下模拟 sops。未设置模式标记时（正常
// 测试运行）直接返回；辅助模式下断言 -- 之后的参数严格为
// decrypt --input-type yaml --output-type yaml <helperSecretPath>，再按模式
// 向 stdout 写明文并以 0 退出，或向 stderr 写禁止值并以非 0 退出。
func TestSOPSHelperProcess(t *testing.T) {
	mode := os.Getenv(helperModeEnv)
	if mode == "" {
		return
	}
	separator := slices.Index(os.Args, "--")
	if separator < 0 {
		fmt.Fprintf(os.Stderr, "sops helper: missing -- separator: %q\n", os.Args)
		os.Exit(2)
	}
	got := os.Args[separator+1:]
	want := []string{"decrypt", "--input-type", "yaml", "--output-type", "yaml", helperSecretPath}
	if !slices.Equal(got, want) {
		fmt.Fprintf(os.Stderr, "sops helper: args %q, want %q\n", got, want)
		os.Exit(2)
	}
	switch mode {
	case helperModeEmit:
		fmt.Fprint(os.Stdout, "database:\n  password: actual-secret\n")
		os.Exit(0)
	case helperModeLeak:
		fmt.Fprintln(os.Stderr, os.Getenv(helperTextEnv))
		os.Exit(1)
	case helperModeProbe:
		probe := os.Getenv(helperProbeEnv)
		if probe == "" {
			fmt.Fprintln(os.Stderr, "sops helper: probe env not inherited")
			os.Exit(3)
		}
		fmt.Fprint(os.Stdout, probe)
		os.Exit(0)
	case helperModeEmpty:
		os.Exit(0)
	default:
		fmt.Fprintf(os.Stderr, "sops helper: unknown mode %q\n", mode)
		os.Exit(2)
	}
}

func TestSOPSDecryptorReturnsStdoutWithoutWritingItToErrors(t *testing.T) {
	decryptor := SOPSDecryptor{Binary: helperSOPSBinary(t)}
	payload, err := decryptor.Decrypt(context.Background(), "/repo/user/clear/application.secrets.sops.yaml")
	require.NoError(t, err)
	require.Equal(t, "database:\n  password: actual-secret\n", string(payload))
}

func TestSOPSDecryptorErrorDoesNotContainPlaintext(t *testing.T) {
	decryptor := SOPSDecryptor{Binary: failingHelperSOPSBinary(t, "actual-secret")}
	_, err := decryptor.Decrypt(context.Background(), "/repo/user/clear/application.secrets.sops.yaml")
	require.Error(t, err)
	require.NotContains(t, err.Error(), "actual-secret")
}

// TestSOPSDecryptorPreservesCallerEnvironment 锁定约束：子进程继承调用方
// 环境，SOPS_AGE_KEY、SOPS_AGE_KEY_FILE 等凭证无需包级处理即可生效。
func TestSOPSDecryptorPreservesCallerEnvironment(t *testing.T) {
	t.Setenv(helperModeEnv, helperModeProbe)
	t.Setenv(helperProbeEnv, "age1probe-key-material-passthrough")
	decryptor := SOPSDecryptor{Binary: writeSOPSHelperScript(t)}
	payload, err := decryptor.Decrypt(context.Background(), helperSecretPath)
	require.NoError(t, err)
	require.Equal(t, "age1probe-key-material-passthrough", string(payload))
}

// TestSOPSDecryptorRejectsEmptyOutput 锁定 sops 以 0 退出但无输出的防御分支。
func TestSOPSDecryptorRejectsEmptyOutput(t *testing.T) {
	t.Setenv(helperModeEnv, helperModeEmpty)
	decryptor := SOPSDecryptor{Binary: writeSOPSHelperScript(t)}
	_, err := decryptor.Decrypt(context.Background(), helperSecretPath)
	require.Error(t, err)
	require.Contains(t, err.Error(), "empty output")
	require.NotContains(t, err.Error(), "actual-secret")
}

// TestSOPSDecryptorHonorsContextCancellation 验证上下文已取消时立即失败，
// 不执行解密进程。
func TestSOPSDecryptorHonorsContextCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	decryptor := SOPSDecryptor{Binary: helperSOPSBinary(t)}
	_, err := decryptor.Decrypt(ctx, helperSecretPath)
	require.Error(t, err)
	require.ErrorIs(t, err, context.Canceled)
	require.NotContains(t, err.Error(), "actual-secret")
}

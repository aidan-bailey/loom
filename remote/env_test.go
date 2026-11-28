package remote

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestEnv_KeepsOnlyTheAllowlist(t *testing.T) {
	tests := []struct {
		name string
		env  []string
		want []string
	}{
		{"the prefixes, kept in order", []string{"CARGO_INCREMENTAL=0", "RUSTFLAGS=-Dwarnings", "NEXTEST_PROFILE=ci", "RUST_BACKTRACE=1"},
			[]string{"CARGO_INCREMENTAL=0", "RUSTFLAGS=-Dwarnings", "NEXTEST_PROFILE=ci", "RUST_BACKTRACE=1"}},
		{"TERM", []string{"TERM=xterm-256color"}, []string{"TERM=xterm-256color"}},
		{"what the allowlist leaves out", []string{
			"HOME=/home/me", "PATH=/usr/bin", "LOOM_JOB=3", "LOOM_LAUNCH=x", "ANTHROPIC_API_KEY=k", "GH_TOKEN=t",
			"SSH_AUTH_SOCK=/tmp/agent", "CLAUDE_CONFIG_DIR=/c", "AWS_SECRET_ACCESS_KEY=s",
		}, nil},
		{"names that only look like the allowed ones", []string{"TERMINAL=x", "XRUST=1", "XCARGO_X=1", "cargo_x=1", "rust_log=1", "CARGO=/usr/bin/cargo", "TERM_PROGRAM=x"}, nil},
		{"the prefixes' own paths and tools stay behind", []string{
			"CARGO_HOME=/home/me/.cargo", "RUSTUP_HOME=/home/me/.rustup", "CARGO_TARGET_DIR=/tmp/t", "RUST_SRC_PATH=/x",
			"RUSTC_WRAPPER=sccache", "RUSTC_WORKSPACE_WRAPPER=w", "RUSTC=/usr/bin/rustc", "RUSTDOC=/usr/bin/rustdoc",
			"CARGO_BUILD_RUSTC=/usr/bin/rustc", "CARGO_BUILD_RUSTDOC=/usr/bin/rustdoc", "RUSTUP_TOOLCHAIN=/opt/toolchain",
			"CARGO_TARGET_X86_64_UNKNOWN_LINUX_GNU_LINKER=/usr/bin/ld", "CARGO_TARGET_X86_64_UNKNOWN_LINUX_GNU_RUNNER=qemu",
		}, nil},
		{"Cargo's credentials stay behind", []string{
			"CARGO_REGISTRY_TOKEN=t", "CARGO_REGISTRIES_MINE_TOKEN=t", "CARGO_REGISTRIES_MINE_INDEX=sparse+https://example.com/",
			"CARGO_REGISTRY_DEFAULT=mine", "CARGO_NET_TOKEN=t",
		}, nil},
		{"Cargo's other host settings stay behind", []string{
			"CARGO_HTTP_PROXY=http://user:pw@proxy:3128", "CARGO_HTTP_CAINFO=/etc/ca.pem", "CARGO_INSTALL_ROOT=/home/me/.local", "RUSTUP_ROOT=/opt/rustup",
		}, nil},
		{"a name that merely contains an excepted ending or prefix", []string{"CARGO_HOMEDIR=1", "RUST_DIRECT=1", "CARGO_PATHS=1", "RUSTC_WRAPPERS=1", "CARGO_TOKENS=1", "RUST_LINKERS=1", "CARGO_REGISTRYX=1", "CARGO_BUILD_RUSTCFLAGS=1", "CARGO_ROOTS=1", "CARGO_HTTPX=1"},
			[]string{"CARGO_HOMEDIR=1", "RUST_DIRECT=1", "CARGO_PATHS=1", "RUSTC_WRAPPERS=1", "CARGO_TOKENS=1", "RUST_LINKERS=1", "CARGO_REGISTRYX=1", "CARGO_BUILD_RUSTCFLAGS=1", "CARGO_ROOTS=1", "CARGO_HTTPX=1"}},
		{"entries that are not NAME=value", []string{"CARGO_X", "=v", "", "TERM"}, nil},
		{"an empty value, and a value holding equals signs", []string{"TERM=", "RUSTFLAGS=-C a=b"}, []string{"TERM=", "RUSTFLAGS=-C a=b"}},
		{"a repeated name stays repeated", []string{"RUST_LOG=a", "RUST_LOG=b"}, []string{"RUST_LOG=a", "RUST_LOG=b"}},
		{"no environment", nil, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := Env(tc.env, nil)
			if tc.want == nil {
				assert.Empty(t, got)
				return
			}
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestEnv_NamesPassWhatTheAllowlistLeavesOut(t *testing.T) {
	env := []string{"HOME=/h", "MY_TOKEN=t", "RUST_LOG=debug", "CARGO_HOME=/c", "RUSTC_WRAPPER=sccache", "CARGO_REGISTRY_TOKEN=r", "CARGO_REGISTRIES_MINE_INDEX=i", "RUSTUP_TOOLCHAIN=nightly", "CARGO_HTTP_PROXY=p", "OTHER=o"}
	got := Env(env, []string{"MY_TOKEN", "RUSTC_WRAPPER", "CARGO_HOME", "CARGO_REGISTRY_TOKEN", "CARGO_REGISTRIES_MINE_INDEX", "RUSTUP_TOOLCHAIN", "CARGO_HTTP_PROXY", "ABSENT"})
	assert.Equal(t, []string{"MY_TOKEN=t", "RUST_LOG=debug", "CARGO_HOME=/c", "RUSTC_WRAPPER=sccache", "CARGO_REGISTRY_TOKEN=r", "CARGO_REGISTRIES_MINE_INDEX=i", "RUSTUP_TOOLCHAIN=nightly", "CARGO_HTTP_PROXY=p"}, got,
		"named entries pass, even an excepted name, in the environment's order; an absent one adds nothing")

	assert.Empty(t, Env([]string{"MY_TOKEN_2=t", "my_token=t", "MY=t"}, []string{"MY_TOKEN"}), "a name matches exactly, with its case")
	assert.Empty(t, Env([]string{"=v", "HOME=/h"}, []string{""}), "an empty name in names matches nothing, and an entry with no name is dropped")
}

func TestSecretFile(t *testing.T) {
	tests := []struct {
		name     string
		paths    []string
		patterns []string
		want     string // "" for none
	}{
		{"a dot env file", []string{"src/main.rs", ".env"}, nil, ".env"},
		{"a dot env variant in a folder", []string{"app/.env.local"}, nil, "app/.env.local"},
		{"a pem", []string{"certs/server.pem"}, nil, "certs/server.pem"},
		{"a key", []string{"deploy/tls.key"}, nil, "deploy/tls.key"},
		{"an ssh key", []string{"home/.ssh/id_ed25519"}, nil, "home/.ssh/id_ed25519"},
		{"a credentials file", []string{"cloud/credentials.json"}, nil, "cloud/credentials.json"},
		{"the first secret in the list's order", []string{"a/ok.txt", "b/x.pem", "a/.env"}, nil, "b/x.pem"},
		{"names that look like a secret only in part", []string{"src/environment.rs", "src/identity.rs", "doc/pem.txt", "src/keyboard.rs", "a.env", "my_credentials"}, nil, ""},
		{"only the base name counts", []string{".env/readme.md", "secrets.pem/readme.md", "id_rsa/readme.md"}, nil, ""},
		{"no paths", nil, nil, ""},
		{"a pattern holding a slash matches no base name", []string{"secrets/a.txt", "config/prod.json"}, []string{"secrets/*", "config/prod.json"}, ""},
		{"the workspace's patterns add to the defaults", []string{"certs/a.p12"}, []string{"*.p12"}, "certs/a.p12"},
		{"without them the same path is shipped", []string{"certs/a.p12"}, nil, ""},
		{"a workspace pattern does not drop a default", []string{"x/.env"}, []string{"*.p12"}, "x/.env"},
		{"a pattern that cannot be evaluated counts as a match", []string{"a.txt", "b.txt"}, []string{"["}, "a.txt"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, found := SecretFile(tc.paths, tc.patterns)
			assert.Equal(t, tc.want, got)
			assert.Equal(t, tc.want != "", found)
		})
	}
}

func TestDefaultSecretPatterns(t *testing.T) {
	assert.Equal(t, []string{".env*", "*.pem", "*.key", "id_*", "credentials*"}, DefaultSecretPatterns)
	for _, p := range DefaultSecretPatterns {
		assert.NoError(t, ValidPattern(p), p)
	}
}

func TestValidPattern(t *testing.T) {
	tests := []struct {
		name string
		in   string
		ok   bool
	}{
		{"a glob", "*.pem", true},
		{"a dot env glob", ".env*", true},
		{"a class", "id_[rd]sa", true},
		{"256 bytes", strings.Repeat("a", 256), true},
		{"257 bytes", strings.Repeat("a", 257), false},
		{"an unclosed class", "[", false},
		{"a class that ends the pattern", "a[", false},
		{"a range that never ends", "[a-", false},
		{"a trailing backslash", `a\`, false},
		{"a folder pattern", "secrets/*", false},
		{"a path", "config/prod.json", false},
		{"a lone slash", "/", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if tc.ok {
				assert.NoError(t, ValidPattern(tc.in))
				return
			}
			assert.Error(t, ValidPattern(tc.in))
		})
	}
	assert.EqualError(t, ValidPattern(strings.Repeat("a", 257)), "a secret pattern is 257 bytes: at most 256")
	assert.EqualError(t, ValidPattern("secrets/*"), `secret pattern "secrets/*" holds a "/": a pattern matches a file's base name`)
}

func TestRepoKey(t *testing.T) {
	assert.Equal(t, "loom-260b68d9", RepoKey("/work/loom"), "the base name, a dash, and the first 8 hex digits of the SHA-256 of the root")
	assert.Regexp(t, `^loom-[0-9a-f]{8}$`, RepoKey("/home/me/src/loom"))
	assert.NotEqual(t, RepoKey("/work/loom"), RepoKey("/home/me/loom"), "two repos of one name apart")
	assert.Equal(t, RepoKey("/work/loom"), RepoKey("/work/loom"), "the same root, the same key")
}

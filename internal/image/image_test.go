package image_test

import (
	"bytes"
	"strings"
	"testing"

	"codebox/internal/image"
)

const testKey = "ssh-ed25519 AAAATESTKEY operator@host"

func generate(t *testing.T, osKey string) string {
	t.Helper()
	var b bytes.Buffer
	if err := image.Generate(&b, image.Options{OS: osKey, AuthorizedKey: testKey}); err != nil {
		t.Fatalf("Generate(%s): %v", osKey, err)
	}
	return b.String()
}

func generateOpts(t *testing.T, opts image.Options) string {
	t.Helper()
	if opts.AuthorizedKey == "" {
		opts.AuthorizedKey = testKey
	}
	var b bytes.Buffer
	if err := image.Generate(&b, opts); err != nil {
		t.Fatalf("Generate(%+v): %v", opts, err)
	}
	return b.String()
}

func TestSupportedOS(t *testing.T) {
	t.Parallel()
	got := image.SupportedOS()
	want := []string{"debian_12", "debian_13", "redhat_10", "ubuntu_24", "ubuntu_26"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("SupportedOS = %v, want %v", got, want)
	}
}

func TestGenerate_BaseImagePerOS(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"debian_12": "FROM docker.io/debian:12.13",
		"debian_13": "FROM docker.io/debian:13.4",
		"ubuntu_24": "FROM docker.io/ubuntu:24.04",
		"ubuntu_26": "FROM docker.io/ubuntu:26.04",
		"redhat_10": "FROM docker.io/redhat/ubi10:10.1",
	}
	for osKey, want := range cases {
		t.Run(osKey, func(t *testing.T) {
			t.Parallel()
			out := generate(t, osKey)
			if !strings.Contains(out, want) {
				t.Errorf("missing %q in:\n%s", want, out)
			}
		})
	}
}

func TestGenerate_SyntaxDirectiveIsFirstLine(t *testing.T) {
	t.Parallel()
	out := generate(t, "debian_13")
	if !strings.HasPrefix(out, "# syntax=docker/dockerfile:1.7\n") {
		t.Fatalf("first line must be the syntax directive:\n%s", out)
	}
}

func TestGenerate_AptUsesCanonicalNames(t *testing.T) {
	t.Parallel()
	out := generate(t, "debian_13")
	for _, p := range []string{"apt-get install", "iputils-ping", "dnsutils", "git", "net-tools"} {
		if !strings.Contains(out, p) {
			t.Errorf("debian_13 missing %q", p)
		}
	}
	if strings.Contains(out, " iputils ") || strings.Contains(out, "bind-utils") {
		t.Errorf("debian_13 should not use Red Hat package names:\n%s", out)
	}
}

func TestGenerate_DnfRemapsPackageNames(t *testing.T) {
	t.Parallel()
	out := generate(t, "redhat_10")
	for _, p := range []string{"dnf install", "iputils", "bind-utils", "git", "net-tools"} {
		if !strings.Contains(out, p) {
			t.Errorf("redhat_10 missing %q", p)
		}
	}
	if strings.Contains(out, "iputils-ping") || strings.Contains(out, "dnsutils") {
		t.Errorf("redhat_10 should not contain Debian package names:\n%s", out)
	}
}

// TestGenerate_BuildToolchainPerFamily pins the build toolchain to the
// distro: apt-family OSes install build-essential alongside the base
// packages; dnf-family OSes ship without a build toolchain.
func TestGenerate_BuildToolchainPerFamily(t *testing.T) {
	t.Parallel()
	for _, osKey := range []string{"debian_12", "debian_13", "ubuntu_24", "ubuntu_26"} {
		out := generate(t, osKey)
		if !strings.Contains(out, "build-essential") {
			t.Errorf("%s missing build-essential", osKey)
		}
	}
	if out := generate(t, "redhat_10"); strings.Contains(out, "build-essential") {
		t.Errorf("redhat_10 should not reference build-essential:\n%s", out)
	}
}

func TestGenerate_PamSudoFixOnlyOnTargetedOS(t *testing.T) {
	t.Parallel()
	const marker = "/etc/pam.d/sudo"
	for _, osKey := range []string{"debian_13", "ubuntu_26", "redhat_10"} {
		if !strings.Contains(generate(t, osKey), marker) {
			t.Errorf("%s expected pam.d/sudo fix", osKey)
		}
	}
	for _, osKey := range []string{"debian_12", "ubuntu_24"} {
		if strings.Contains(generate(t, osKey), marker) {
			t.Errorf("%s should not include pam.d/sudo fix", osKey)
		}
	}
}

// TestGenerate_UserCreation pins the per-OS account flow: Ubuntu renames
// its pre-existing "ubuntu" account to "user" (login, group, home),
// while Debian and Red Hat create a fresh "user". Both paths unlock the
// password slot with usermod -p '*NP'.
func TestGenerate_UserCreation(t *testing.T) {
	t.Parallel()
	for _, osKey := range []string{"ubuntu_24", "ubuntu_26"} {
		osKey := osKey
		t.Run(osKey, func(t *testing.T) {
			t.Parallel()
			out := generate(t, osKey)
			wants := []string{
				"usermod -l user -d /home/user -m -s /bin/bash ubuntu",
				"groupmod -n user ubuntu",
				"usermod -p '*NP' user",
			}
			for _, w := range wants {
				if !strings.Contains(out, w) {
					t.Errorf("%s should rename the ubuntu account: missing %q\n%s", osKey, w, out)
				}
			}
			if strings.Contains(out, "useradd") {
				t.Errorf("%s should rename, not useradd\n%s", osKey, out)
			}
		})
	}
	for _, osKey := range []string{"debian_12", "debian_13", "redhat_10"} {
		osKey := osKey
		t.Run(osKey, func(t *testing.T) {
			t.Parallel()
			out := generate(t, osKey)
			if !strings.Contains(out, "useradd -m -s /bin/bash user") {
				t.Errorf("%s should useradd a fresh user\n%s", osKey, out)
			}
			if strings.Contains(out, "usermod -l user") {
				t.Errorf("%s should not rename an account\n%s", osKey, out)
			}
		})
	}
}

// TestGenerate_BuildOrder pins the section order to the spec — package
// install must come before user creation, sshd, sudoers, init, key, and
// EXPOSE — so cache invalidation behaves predictably.
func TestGenerate_BuildOrder(t *testing.T) {
	t.Parallel()
	out := generate(t, "debian_13")
	sections := []string{
		"FROM ",
		"# Base packages.",
		"# Create user \"user\"",
		"# Configure sshd",
		"# Passwordless sudo",
		"# Init script",
		"# Install the operator's public key.",
		"EXPOSE 2222",
		`CMD ["/usr/local/bin/codebox-init"]`,
	}
	prev := -1
	for _, s := range sections {
		i := strings.Index(out, s)
		if i == -1 {
			t.Fatalf("missing section %q\n%s", s, out)
		}
		if i <= prev {
			t.Fatalf("section %q out of order\n%s", s, out)
		}
		prev = i
	}
}

func TestGenerate_AuthorizedKeyEmbedded(t *testing.T) {
	t.Parallel()
	out := generate(t, "debian_13")
	if !strings.Contains(out, testKey) {
		t.Fatalf("authorized key not embedded:\n%s", out)
	}
	for _, want := range []string{
		"printf '" + testKey + "\\n' > /home/user/.ssh/authorized_keys",
		"chown user:user /home/user/.ssh/authorized_keys",
		"chmod 0600 /home/user/.ssh/authorized_keys",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("authorized_keys write missing or malformed (%q):\n%s", want, out)
		}
	}
}

func TestGenerate_GeneratesHostKeys(t *testing.T) {
	t.Parallel()
	for _, osKey := range []string{"debian_12", "debian_13", "ubuntu_24", "ubuntu_26", "redhat_10"} {
		out := generate(t, osKey)
		if !strings.Contains(out, "ssh-keygen -A") {
			t.Errorf("%s missing ssh-keygen -A for host-key generation", osKey)
		}
	}
}

func TestGenerate_SshdConfigDPath(t *testing.T) {
	t.Parallel()
	out := generate(t, "debian_13")
	if !strings.Contains(out, "/etc/ssh/sshd_config.d/10-codebox.conf") {
		t.Fatalf("expected sshd_config.d drop-in at priority 10:\n%s", out)
	}
	for _, line := range []string{
		"Port 2222",
		"PubkeyAuthentication yes",
		"PasswordAuthentication no",
		"UsePAM no",
	} {
		if !strings.Contains(out, line) {
			t.Errorf("missing sshd directive %q", line)
		}
	}
}

// TestGenerate_ExtrasOmittedByDefault pins the no-extras baseline: with
// no language/tool flags set, the Dockerfile must not mention any of
// the optional installers.
func TestGenerate_ExtrasOmittedByDefault(t *testing.T) {
	t.Parallel()
	out := generate(t, "debian_13")
	for _, marker := range []string{
		"nvm", "uv/install.sh", "dotnet-install.sh",
		"go.dev/dl/go", "postgresql-client", "DOTNET_CLI_TELEMETRY_OPTOUT",
		"libicu", "USER user", "USER root",
		"claude.ai/install.sh", "HTTPS_PROXY", "tmux",
	} {
		if strings.Contains(out, marker) {
			t.Errorf("default Dockerfile should not mention %q\n%s", marker, out)
		}
	}
}

// TestGenerate_TmuxInstallsPackage pins that --tmux adds the tmux
// package to the root-scoped install layer on both package-manager
// families (the name is identical on apt and dnf, so no remap).
func TestGenerate_TmuxInstallsPackage(t *testing.T) {
	t.Parallel()
	for _, osKey := range []string{"debian_13", "redhat_10"} {
		osKey := osKey
		t.Run(osKey, func(t *testing.T) {
			t.Parallel()
			out := generateOpts(t, image.Options{OS: osKey, Tmux: true})
			if !strings.Contains(out, "tmux") {
				t.Errorf("%s with Tmux should install tmux:\n%s", osKey, out)
			}
		})
	}
}

func TestGenerate_HTTPSProxyExportsInProfile(t *testing.T) {
	t.Parallel()
	out := generateOpts(t, image.Options{OS: "debian_13", HTTPSProxy: "http://proxy.corp:3128"})
	// HTTP_PROXY mirrors HTTPS_PROXY and NO_PROXY exempts the loopback
	// addresses; all three land in the same login profile.
	wants := []string{
		`echo 'export HTTPS_PROXY="http://proxy.corp:3128"' >> /home/user/.profile`,
		`echo 'export HTTP_PROXY="http://proxy.corp:3128"' >> /home/user/.profile`,
		`echo 'export NO_PROXY="localhost,127.0.0.1"' >> /home/user/.profile`,
	}
	for _, want := range wants {
		if !strings.Contains(out, want) {
			t.Fatalf("Dockerfile missing %q\n%s", want, out)
		}
	}
	// The proxy must NOT become an ENV directive — build-time
	// downloads should continue to use the builder host's network.
	if strings.Contains(out, "ENV HTTPS_PROXY") {
		t.Fatalf("HTTPS_PROXY should not be emitted as an ENV directive:\n%s", out)
	}
	// The profile export must come AFTER user creation so /home/user
	// exists when the echo runs.
	userIdx := strings.Index(out, `useradd -m -s /bin/bash user`)
	exportIdx := strings.Index(out, "export HTTPS_PROXY=")
	if userIdx < 0 || exportIdx < 0 || exportIdx <= userIdx {
		t.Fatalf("HTTPS_PROXY export must follow user creation:\n%s", out)
	}
}

// TestGenerate_HTTPSProxyUsesPerFamilyProfile pins the per-family
// login-profile file: apt-family distros write to .profile, dnf-family
// distros write to .bash_profile.
func TestGenerate_HTTPSProxyUsesPerFamilyProfile(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"debian_13": "/home/user/.profile",
		"redhat_10": "/home/user/.bash_profile",
	}
	for osKey, profile := range cases {
		osKey, profile := osKey, profile
		t.Run(osKey, func(t *testing.T) {
			t.Parallel()
			out := generateOpts(t, image.Options{OS: osKey, HTTPSProxy: "http://proxy:3128"})
			want := `echo 'export HTTPS_PROXY="http://proxy:3128"' >> ` + profile
			if !strings.Contains(out, want) {
				t.Fatalf("%s should append HTTPS_PROXY export to %s\n%s", osKey, profile, out)
			}
		})
	}
}

// TestGenerate_HTTPSProxyEscapesSingleQuotes guards against an
// embedded apostrophe in the proxy value (e.g. an unusual password)
// breaking the surrounding `echo '...'` invocation. The escape
// pattern is the standard `'\”` shell idiom.
func TestGenerate_HTTPSProxyEscapesSingleQuotes(t *testing.T) {
	t.Parallel()
	out := generateOpts(t, image.Options{
		OS:         "debian_13",
		HTTPSProxy: `http://us'er:pw@proxy:3128`,
	})
	want := `echo 'export HTTPS_PROXY="http://us'\''er:pw@proxy:3128"' >> /home/user/.profile`
	if !strings.Contains(out, want) {
		t.Fatalf("expected shell-escaped apostrophe in the export line\nwant: %q\nout:\n%s", want, out)
	}
}

func TestGenerate_HTTPSProxyOmittedWhenEmpty(t *testing.T) {
	t.Parallel()
	out := generate(t, "debian_13")
	if strings.Contains(out, "HTTPS_PROXY") {
		t.Fatalf("Dockerfile must not mention HTTPS_PROXY by default:\n%s", out)
	}
}

func TestGenerate_ClaudeInstall(t *testing.T) {
	t.Parallel()
	out := generateOpts(t, image.Options{OS: "debian_13", Claude: true})
	wants := []string{
		"USER user",
		"# Install Claude Code.",
		"curl -fsSL https://claude.ai/install.sh | bash",
		`echo 'export PATH="$HOME/.local/bin:$PATH"' >> /home/user/.profile`,
		"USER root",
	}
	for _, want := range wants {
		if !strings.Contains(out, want) {
			t.Errorf("Claude layer missing %q\n%s", want, out)
		}
	}
}

// TestGenerate_ClaudeDisablesTelemetry pins that the --claude layer
// exports DISABLE_TELEMETRY=1 to the login profile so Claude Code's
// telemetry and data collection stay off in interactive shells.
func TestGenerate_ClaudeDisablesTelemetry(t *testing.T) {
	t.Parallel()
	out := generateOpts(t, image.Options{OS: "debian_13", Claude: true})
	want := "echo 'export DISABLE_TELEMETRY=1' >> /home/user/.profile"
	if !strings.Contains(out, want) {
		t.Fatalf("Claude layer should export DISABLE_TELEMETRY=1:\nwant: %q\nout:\n%s", want, out)
	}
}

// TestGenerate_TelemetryOptOutOmittedWhenDisabled keeps the Claude
// telemetry opt-out off the no-agent baseline.
func TestGenerate_TelemetryOptOutOmittedWhenDisabled(t *testing.T) {
	t.Parallel()
	out := generate(t, "debian_13")
	if strings.Contains(out, "DISABLE_TELEMETRY") {
		t.Fatalf("DISABLE_TELEMETRY must not appear without --claude:\n%s", out)
	}
	if strings.Contains(out, "OPENCODE_ENABLE_TELEMETRY") {
		t.Fatalf("OPENCODE_ENABLE_TELEMETRY must not appear without --opencode:\n%s", out)
	}
}

// TestGenerate_ClaudeWritesOnboardingJSON pins the second half of the
// --claude layer: a /home/user/.claude.json with hasCompletedOnboarding
// pre-set so the CLI does not prompt on first run inside the sandbox.
// The file is dropped with --chown=user:user so the in-container user
// owns it.
func TestGenerate_ClaudeWritesOnboardingJSON(t *testing.T) {
	t.Parallel()
	out := generateOpts(t, image.Options{OS: "debian_13", Claude: true})
	wants := []string{
		"printf '",
		"> /home/user/.claude.json",
		"chown user:user /home/user/.claude.json",
		`"hasCompletedOnboarding": true`,
	}
	for _, want := range wants {
		if !strings.Contains(out, want) {
			t.Errorf("Claude onboarding file missing %q\n%s", want, out)
		}
	}
	// The onboarding JSON must follow the install RUN so the file is
	// added only when the binary has just landed in the layer above.
	installIdx := strings.Index(out, "https://claude.ai/install.sh")
	jsonIdx := strings.Index(out, "/home/user/.claude.json")
	if installIdx < 0 || jsonIdx < 0 || jsonIdx <= installIdx {
		t.Fatalf("onboarding JSON should appear after the install step:\n%s", out)
	}
}

// TestGenerate_ClaudeWritesBypassPermissionsSettings pins that the
// --claude layer drops /home/user/.claude/settings.json with
// permissions.defaultMode set to "bypassPermissions" so every tool
// call inside the sandbox is auto-approved with no interactive
// prompts. The settings file must live under ~/.claude/settings.json
// (not in ~/.claude.json) because that is where the CLI reads the
// permissions block.
func TestGenerate_ClaudeWritesBypassPermissionsSettings(t *testing.T) {
	t.Parallel()
	out := generateOpts(t, image.Options{OS: "debian_13", Claude: true})
	wants := []string{
		"> /home/user/.claude/settings.json",
		"chown user:user /home/user/.claude/settings.json",
		`"permissions":`,
		`"defaultMode": "bypassPermissions"`,
		`"includeCoAuthoredBy": false`,
	}
	for _, want := range wants {
		if !strings.Contains(out, want) {
			t.Errorf("Claude settings.json missing %q\n%s", want, out)
		}
	}
	// settings.json must follow the install RUN so the file lands only
	// once the binary has been dropped in the layer above.
	installIdx := strings.Index(out, "https://claude.ai/install.sh")
	settingsIdx := strings.Index(out, "/home/user/.claude/settings.json")
	if installIdx < 0 || settingsIdx < 0 || settingsIdx <= installIdx {
		t.Fatalf("settings.json should appear after the install step:\n%s", out)
	}
}

// TestGenerate_ClaudeOnboardingFileOmittedWhenDisabled keeps the
// onboarding and settings writes off the no-claude baseline.
func TestGenerate_ClaudeOnboardingFileOmittedWhenDisabled(t *testing.T) {
	t.Parallel()
	out := generate(t, "debian_13")
	if strings.Contains(out, "/home/user/.claude.json") {
		t.Fatalf(".claude.json must not be emitted without --claude:\n%s", out)
	}
	if strings.Contains(out, "/home/user/.claude/settings.json") {
		t.Fatalf(".claude/settings.json must not be emitted without --claude:\n%s", out)
	}
}

// TestGenerate_ClaudeInstallUsesHTTPSProxy pins the contract that
// --https-proxy is exported inline for the Claude install RUN so
// curl + any sub-downloads the install script performs route through
// the proxy. The proxy must still be absent from the rest of the
// build (no ENV directive).
func TestGenerate_ClaudeInstallUsesHTTPSProxy(t *testing.T) {
	t.Parallel()
	out := generateOpts(t, image.Options{
		OS:         "debian_13",
		Claude:     true,
		HTTPSProxy: "http://proxy.corp:3128",
	})
	want := "RUN export HTTPS_PROXY='http://proxy.corp:3128' " +
		"HTTP_PROXY='http://proxy.corp:3128' NO_PROXY='localhost,127.0.0.1' && " +
		"curl -fsSL https://claude.ai/install.sh | bash"
	if !strings.Contains(out, want) {
		t.Fatalf("Claude install should export HTTPS_PROXY inline:\nwant: %q\nout:\n%s", want, out)
	}
	if strings.Contains(out, "ENV HTTPS_PROXY") {
		t.Fatalf("--https-proxy must not become an ENV directive:\n%s", out)
	}
}

// TestGenerate_ClaudeInstallNoProxyByDefault keeps the proxy-less
// Claude install as a bare curl invocation — no spurious HTTPS_PROXY
// export when --https-proxy is absent.
func TestGenerate_ClaudeInstallNoProxyByDefault(t *testing.T) {
	t.Parallel()
	out := generateOpts(t, image.Options{OS: "debian_13", Claude: true})
	if strings.Contains(out, "HTTPS_PROXY=") &&
		!strings.Contains(out, "export HTTPS_PROXY=") /* never set if proxy unset */ {
		// We want zero HTTPS_PROXY mentions in this configuration.
		t.Fatalf("Claude install without --https-proxy must not reference HTTPS_PROXY:\n%s", out)
	}
	// Equivalent direct assertion: a bare curl line must be present.
	const bare = "RUN curl -fsSL https://claude.ai/install.sh | bash"
	if !strings.Contains(out, bare) {
		t.Fatalf("expected bare curl install line:\n%s", out)
	}
}

// TestGenerate_ClaudeInstallProxyEscapesSingleQuotes guards an
// embedded apostrophe in the proxy value from breaking the
// surrounding `export HTTPS_PROXY='...'` wrapper.
func TestGenerate_ClaudeInstallProxyEscapesSingleQuotes(t *testing.T) {
	t.Parallel()
	out := generateOpts(t, image.Options{
		OS:         "debian_13",
		Claude:     true,
		HTTPSProxy: `http://us'er:pw@proxy:3128`,
	})
	want := `RUN export HTTPS_PROXY='http://us'\''er:pw@proxy:3128' ` +
		`HTTP_PROXY='http://us'\''er:pw@proxy:3128' NO_PROXY='localhost,127.0.0.1' && ` +
		`curl -fsSL https://claude.ai/install.sh | bash`
	if !strings.Contains(out, want) {
		t.Fatalf("expected shell-escaped apostrophe in inline proxy export\nwant: %q\nout:\n%s",
			want, out)
	}
}

// TestGenerate_ClaudeInstall_RedHatProfile pins the per-family
// profile file: dnf-family distros append the PATH export to
// .bash_profile, not .profile.
func TestGenerate_ClaudeInstall_RedHatProfile(t *testing.T) {
	t.Parallel()
	out := generateOpts(t, image.Options{OS: "redhat_10", Claude: true})
	want := `echo 'export PATH="$HOME/.local/bin:$PATH"' >> /home/user/.bash_profile`
	if !strings.Contains(out, want) {
		t.Fatalf("Claude layer should append PATH export to .bash_profile\n%s", out)
	}
}

// TestGenerate_ClaudeWithPythonSharesPathExport guards against the
// duplicate `export PATH="$HOME/.local/bin:$PATH"` line that would
// appear if both layers wrote it independently. The shared line must
// be emitted exactly once when both --claude and --python are set.
func TestGenerate_ClaudeWithPythonSharesPathExport(t *testing.T) {
	t.Parallel()
	out := generateOpts(t, image.Options{OS: "debian_13", Claude: true, Python: "3.13"})
	const line = `echo 'export PATH="$HOME/.local/bin:$PATH"' >> /home/user/.profile`
	if got := strings.Count(out, line); got != 1 {
		t.Fatalf("expected exactly one PATH export, got %d\n%s", got, out)
	}
}

// TestGenerate_OpencodeInstall pins the --opencode layer: it runs as
// USER user, installs opencode 2 via its native installer (with
// --no-modify-path so it leaves rc files alone), and appends the
// installer's $HOME/.opencode/bin to the login profile's PATH.
func TestGenerate_OpencodeInstall(t *testing.T) {
	t.Parallel()
	out := generateOpts(t, image.Options{OS: "debian_13", Opencode: true})
	wants := []string{
		"USER user",
		"# Install opencode 2.",
		"curl -fsSL https://opencode.ai/v2/install | bash -s -- --no-modify-path",
		`echo 'export PATH="$HOME/.opencode/bin:$PATH"' >> /home/user/.profile`,
		"USER root",
	}
	for _, want := range wants {
		if !strings.Contains(out, want) {
			t.Errorf("opencode layer missing %q\n%s", want, out)
		}
	}
}

// TestGenerate_OpencodeDisablesTelemetry pins that the --opencode layer
// exports OPENCODE_ENABLE_TELEMETRY=0 to the login profile so opencode's
// telemetry and data collection stay off in interactive shells.
func TestGenerate_OpencodeDisablesTelemetry(t *testing.T) {
	t.Parallel()
	out := generateOpts(t, image.Options{OS: "debian_13", Opencode: true})
	want := "echo 'export OPENCODE_ENABLE_TELEMETRY=0' >> /home/user/.profile"
	if !strings.Contains(out, want) {
		t.Fatalf("opencode layer should export OPENCODE_ENABLE_TELEMETRY=0:\nwant: %q\nout:\n%s", want, out)
	}
}

// TestGenerate_OpencodeInstallUsesHTTPSProxy mirrors the Claude proxy
// contract: --https-proxy is exported inline for the opencode install
// RUN and never leaks into an ENV directive.
func TestGenerate_OpencodeInstallUsesHTTPSProxy(t *testing.T) {
	t.Parallel()
	out := generateOpts(t, image.Options{
		OS:         "debian_13",
		Opencode:   true,
		HTTPSProxy: "http://proxy.corp:3128",
	})
	want := "RUN export HTTPS_PROXY='http://proxy.corp:3128' " +
		"HTTP_PROXY='http://proxy.corp:3128' NO_PROXY='localhost,127.0.0.1' && " +
		"curl -fsSL https://opencode.ai/v2/install | bash -s -- --no-modify-path"
	if !strings.Contains(out, want) {
		t.Fatalf("opencode install should export HTTPS_PROXY inline:\nwant: %q\nout:\n%s", want, out)
	}
	if strings.Contains(out, "ENV HTTPS_PROXY") {
		t.Fatalf("--https-proxy must not become an ENV directive:\n%s", out)
	}
}

// TestGenerate_OpencodeInstall_RedHatProfile pins the per-family profile
// file: dnf-family distros append the PATH export to .bash_profile.
func TestGenerate_OpencodeInstall_RedHatProfile(t *testing.T) {
	t.Parallel()
	out := generateOpts(t, image.Options{OS: "redhat_10", Opencode: true})
	want := `echo 'export PATH="$HOME/.opencode/bin:$PATH"' >> /home/user/.bash_profile`
	if !strings.Contains(out, want) {
		t.Fatalf("opencode layer should append PATH export to .bash_profile\n%s", out)
	}
}

// TestGenerate_OpencodeOmittedWhenDisabled keeps the opencode install
// off the no-agent baseline.
func TestGenerate_OpencodeOmittedWhenDisabled(t *testing.T) {
	t.Parallel()
	out := generate(t, "debian_13")
	if strings.Contains(out, "opencode") {
		t.Fatalf("opencode must not be referenced without --opencode:\n%s", out)
	}
}

// TestGenerate_CodexInstall pins the --codex layer: it runs as USER
// user, installs via the native installer, and — because the installer
// drops the binary into $HOME/.local/bin — relies on the shared PATH
// export rather than emitting its own.
func TestGenerate_CodexInstall(t *testing.T) {
	t.Parallel()
	out := generateOpts(t, image.Options{OS: "debian_13", Codex: true})
	wants := []string{
		"USER user",
		"# Install OpenAI Codex CLI.",
		"curl -fsSL https://chatgpt.com/codex/install.sh | bash",
		`echo 'export PATH="$HOME/.local/bin:$PATH"' >> /home/user/.profile`,
		"USER root",
	}
	for _, want := range wants {
		if !strings.Contains(out, want) {
			t.Errorf("Codex layer missing %q\n%s", want, out)
		}
	}
}

// TestGenerate_CodexNoTelemetryOptOut pins that the --codex layer emits
// no telemetry env-var nudge: Codex ships with OpenTelemetry disabled by
// default, so unlike the Claude and opencode layers it needs none.
func TestGenerate_CodexNoTelemetryOptOut(t *testing.T) {
	t.Parallel()
	out := generateOpts(t, image.Options{OS: "debian_13", Codex: true})
	for _, unwanted := range []string{"DISABLE_TELEMETRY", "OPENCODE_ENABLE_TELEMETRY", "TELEMETRY_OPTOUT"} {
		if strings.Contains(out, unwanted) {
			t.Fatalf("Codex layer must not export %q:\n%s", unwanted, out)
		}
	}
}

// TestGenerate_CodexInstallUsesHTTPSProxy mirrors the Claude proxy
// contract: --https-proxy is exported inline for the codex install RUN
// and never leaks into an ENV directive.
func TestGenerate_CodexInstallUsesHTTPSProxy(t *testing.T) {
	t.Parallel()
	out := generateOpts(t, image.Options{
		OS:         "debian_13",
		Codex:      true,
		HTTPSProxy: "http://proxy.corp:3128",
	})
	want := "RUN export HTTPS_PROXY='http://proxy.corp:3128' " +
		"HTTP_PROXY='http://proxy.corp:3128' NO_PROXY='localhost,127.0.0.1' && " +
		"curl -fsSL https://chatgpt.com/codex/install.sh | bash"
	if !strings.Contains(out, want) {
		t.Fatalf("Codex install should export HTTPS_PROXY inline:\nwant: %q\nout:\n%s", want, out)
	}
	if strings.Contains(out, "ENV HTTPS_PROXY") {
		t.Fatalf("--https-proxy must not become an ENV directive:\n%s", out)
	}
}

// TestGenerate_CodexSharesPathExportWithClaude guards against a duplicate
// `$HOME/.local/bin` PATH export: both --codex and --claude land binaries
// there, so the shared line must appear exactly once when both are set.
func TestGenerate_CodexSharesPathExportWithClaude(t *testing.T) {
	t.Parallel()
	out := generateOpts(t, image.Options{OS: "debian_13", Codex: true, Claude: true})
	const line = `echo 'export PATH="$HOME/.local/bin:$PATH"' >> /home/user/.profile`
	if got := strings.Count(out, line); got != 1 {
		t.Fatalf("expected exactly one PATH export, got %d\n%s", got, out)
	}
}

// TestGenerate_CodexAloneExportsPath pins that --codex on its own still
// adds $HOME/.local/bin to PATH even when neither --claude nor --python
// is set.
func TestGenerate_CodexAloneExportsPath(t *testing.T) {
	t.Parallel()
	out := generateOpts(t, image.Options{OS: "debian_13", Codex: true})
	const line = `echo 'export PATH="$HOME/.local/bin:$PATH"' >> /home/user/.profile`
	if !strings.Contains(out, line) {
		t.Fatalf("--codex alone should export $HOME/.local/bin on PATH\n%s", out)
	}
}

// TestGenerate_CodexOmittedWhenDisabled keeps the codex install off the
// no-agent baseline.
func TestGenerate_CodexOmittedWhenDisabled(t *testing.T) {
	t.Parallel()
	out := generate(t, "debian_13")
	if strings.Contains(out, "codex") {
		t.Fatalf("codex must not be referenced without --codex:\n%s", out)
	}
}

// TestGenerate_PythonAloneStillExportsPath pins that the previous
// behaviour — `--python` alone adding `$HOME/.local/bin` to PATH — is
// preserved after the refactor that moved the line out of renderPython.
func TestGenerate_PythonAloneStillExportsPath(t *testing.T) {
	t.Parallel()
	out := generateOpts(t, image.Options{OS: "debian_13", Python: "3.13"})
	want := `echo 'export PATH="$HOME/.local/bin:$PATH"' >> /home/user/.profile`
	if !strings.Contains(out, want) {
		t.Fatalf("Python-only build should still export $HOME/.local/bin:\n%s", out)
	}
}

func TestGenerate_PsqlInstall(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"debian_13": "postgresql-client",
		"redhat_10": "postgresql",
	}
	for osKey, want := range cases {
		osKey, want := osKey, want
		t.Run(osKey, func(t *testing.T) {
			t.Parallel()
			out := generateOpts(t, image.Options{OS: osKey, Psql: true})
			if !strings.Contains(out, want) {
				t.Fatalf("%s with --psql should install %q\n%s", osKey, want, out)
			}
		})
	}
}

// TestGenerate_PodmanInstall pins the --podman layer: the engine and
// the rootless networking/storage stack (passt for pasta networking)
// are installed, the per-user containers.conf empties default_sysctls,
// the per-user registries.conf adds docker.io, and /etc/subuid and
// /etc/subgid get the reserved root/user ranges.
func TestGenerate_PodmanInstall(t *testing.T) {
	t.Parallel()
	out := generateOpts(t, image.Options{OS: "debian_13", Podman: true})
	wants := []string{
		"podman", "podman-compose", "passt", "uidmap",
		"fuse-overlayfs", "nftables", "aardvark-dns",
		"# Configure rootless Podman inside the instance.",
		`printf 'root:1:65535\nuser:1:999\nuser:1001:64535\n' > /etc/subuid`,
		`printf 'root:1:65535\nuser:1:999\nuser:1001:64535\n' > /etc/subgid`,
		"> /home/user/.config/containers/containers.conf",
		"[containers]",
		"default_sysctls = []",
		"> /home/user/.config/containers/registries.conf",
		"[registries.search]",
		`registries = ['\''docker.io'\'']`,
		"RUN chown -R user:user /home/user/.config",
	}
	for _, want := range wants {
		if !strings.Contains(out, want) {
			t.Errorf("Podman layer missing %q\n%s", want, out)
		}
	}
	// pasta is Podman's default rootless network command, so no
	// containers.conf network key is written.
	if strings.Contains(out, "default_rootless_network_cmd") {
		t.Errorf("should not pin default_rootless_network_cmd (pasta is the default)\n%s", out)
	}
	if strings.Contains(out, "slirp4netns") {
		t.Errorf("slirp4netns is no longer installed or configured\n%s", out)
	}
}

// TestGenerate_PodmanSubIDStartUniform pins that the second subordinate
// ID range starts at 1001 on every supported OS — the Ubuntu user
// rename keeps "user" at UID 1000 the way it lands on Debian/Red Hat.
func TestGenerate_PodmanSubIDStartUniform(t *testing.T) {
	t.Parallel()
	for _, osKey := range []string{"debian_12", "debian_13", "ubuntu_24", "ubuntu_26", "redhat_10"} {
		osKey := osKey
		t.Run(osKey, func(t *testing.T) {
			t.Parallel()
			out := generateOpts(t, image.Options{OS: osKey, Podman: true})
			for _, f := range []string{"/etc/subuid", "/etc/subgid"} {
				want := `printf 'root:1:65535\nuser:1:999\nuser:1001:64535\n' > ` + f
				if !strings.Contains(out, want) {
					t.Errorf("%s should write %q\n%s", osKey, want, out)
				}
			}
		})
	}
}

// TestGenerate_PodmanRemapsUidmapOnDnf pins the Red Hat package
// remapping: there is no standalone uidmap package, the new[ug]idmap
// helpers ship in shadow-utils.
func TestGenerate_PodmanRemapsUidmapOnDnf(t *testing.T) {
	t.Parallel()
	out := generateOpts(t, image.Options{OS: "redhat_10", Podman: true})
	if !strings.Contains(out, "shadow-utils") {
		t.Fatalf("redhat_10 with --podman should install shadow-utils for uidmap\n%s", out)
	}
	if strings.Contains(out, " uidmap ") {
		t.Errorf("redhat_10 should not reference the Debian uidmap package name\n%s", out)
	}
}

// TestGenerate_PodmanInstallOnDnf pins the Red Hat install flow: the dnf
// set omits podman-compose (which comes from PyPI via pip) and pulls
// python3-pip so pip3 exists.
func TestGenerate_PodmanInstallOnDnf(t *testing.T) {
	t.Parallel()
	out := generateOpts(t, image.Options{OS: "redhat_10", Podman: true})
	wants := []string{
		"python3-pip",
		"pip3 install podman-compose",
	}
	for _, w := range wants {
		if !strings.Contains(out, w) {
			t.Errorf("redhat_10 podman install missing %q\n%s", w, out)
		}
	}
	// podman-compose comes only from pip — it must not also appear in the
	// dnf install list, so the sole mention is the pip3 invocation.
	if got := strings.Count(out, "podman-compose"); got != 1 {
		t.Errorf("podman-compose should be mentioned once (the pip install), got %d\n%s", got, out)
	}
}

// TestGenerate_PodmanRunsBeforeClaude pins that the Podman setup is
// emitted before the agent install so an agent can drive containers as
// part of its first task.
func TestGenerate_PodmanRunsBeforeClaude(t *testing.T) {
	t.Parallel()
	out := generateOpts(t, image.Options{OS: "debian_13", Podman: true, Claude: true})
	podmanIdx := strings.Index(out, "# Configure rootless Podman inside the instance.")
	claudeIdx := strings.Index(out, "# Install Claude Code.")
	if podmanIdx < 0 || claudeIdx < 0 || podmanIdx >= claudeIdx {
		t.Fatalf("Podman setup must precede the Claude install:\n%s", out)
	}
}

// TestGenerate_PodmanOmittedByDefault keeps the podman layer off the
// no-flag baseline.
func TestGenerate_PodmanOmittedByDefault(t *testing.T) {
	t.Parallel()
	out := generate(t, "debian_13")
	for _, marker := range []string{
		"containers.conf", "default_sysctls", "/etc/subuid",
		"podman-compose", "passt", "registries.conf", "registries.search",
	} {
		if strings.Contains(out, marker) {
			t.Errorf("default Dockerfile should not mention %q\n%s", marker, out)
		}
	}
}

func TestGenerate_GolangInstall(t *testing.T) {
	t.Parallel()
	common := []string{
		`case "$arch" in x86_64) arch=amd64;; aarch64) arch=arm64;;`,
		`f="$v.linux-$arch.tar.gz"`,
		`curl -fsSL "https://dl.google.com/go/$f" -o "/tmp/$f"`,
		`curl -fsSL "https://dl.google.com/go/$f.sha256")  /tmp/$f" | sha256sum -c -`,
		`tar -C /usr/local -xzf "/tmp/$f"`,
		`echo 'export PATH="/usr/local/go/bin:$PATH"' >> /home/user/.profile`,
	}
	cases := []struct {
		name    string
		version string
		wants   []string
		absent  []string
	}{
		{
			name:    "exact patch",
			version: "1.26.3",
			wants:   []string{"# Install Go 1.26.3", `v="go1.26.3"`},
			absent:  []string{"mode=json"},
		},
		{
			name:    "minor line resolves latest patch",
			version: "1.26",
			wants: []string{
				"# Install Go 1.26",
				"https://go.dev/dl/?mode=json&include=all",
				`grep -o '"go1\.26\.[0-9]*"'`,
				"sort -uV | tail -n 1",
				`echo "no Go 1.26 release found" >&2; exit 1;`,
			},
			absent: []string{`v="go1.26"`},
		},
		{
			name:    "newer minor line resolves its own patches",
			version: "1.27",
			wants:   []string{"# Install Go 1.27", `grep -o '"go1\.27\.[0-9]*"'`},
			absent:  []string{`go1\.26`},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			out := generateOpts(t, image.Options{OS: "debian_13", Golang: tc.version})
			for _, want := range append(tc.wants, common...) {
				if !strings.Contains(out, want) {
					t.Errorf("Go layer missing %q\n%s", want, out)
				}
			}
			for _, bad := range tc.absent {
				if strings.Contains(out, bad) {
					t.Errorf("Go layer should not contain %q\n%s", bad, out)
				}
			}
		})
	}
}

func TestGenerate_GolangVersionValidation(t *testing.T) {
	t.Parallel()
	cases := []struct {
		version string
		ok      bool
	}{
		{"1.26", true},
		{"1.26.0", true},
		{"1.26.11", true},
		{"1.25", false},
		{"1.25.0", false},
		{"1.27", true},
		{"1.27.4", true},
		{"1.28", false},
		{"1.28.0", false},
		{"1.26.", false},
		{"1.26.01", false},
		{"1.26.x", false},
		{"1.26.1rc1", false},
		{"1.26.1.2", false},
		{"1", false},
	}
	for _, tc := range cases {
		t.Run(tc.version, func(t *testing.T) {
			t.Parallel()
			var b bytes.Buffer
			err := image.Generate(&b, image.Options{OS: "debian_13", AuthorizedKey: testKey, Golang: tc.version})
			if tc.ok && err != nil {
				t.Errorf("Generate(%q) = %v, want nil", tc.version, err)
			}
			if !tc.ok && err == nil {
				t.Errorf("Generate(%q) succeeded, want unsupported-version error", tc.version)
			}
		})
	}
}

func TestGenerate_DotnetInstall(t *testing.T) {
	t.Parallel()
	out := generateOpts(t, image.Options{OS: "debian_13", Dotnet: "10"})
	wants := []string{
		"# Install .NET 10",
		"https://dot.net/v1/dotnet-install.sh",
		"--channel 10.0 --install-dir /usr/local/dotnet",
		"ln -sf /usr/local/dotnet/dotnet /usr/local/bin/dotnet",
		`echo 'export DOTNET_ROOT="/usr/local/dotnet"' >> /home/user/.profile`,
		"echo 'export DOTNET_CLI_TELEMETRY_OPTOUT=1' >> /home/user/.profile",
	}
	for _, want := range wants {
		if !strings.Contains(out, want) {
			t.Errorf(".NET layer missing %q\n%s", want, out)
		}
	}
}

// TestGenerate_DotnetInstallsIcu pins the runtime-library install for the
// .NET SDK: apt-family distros pull libicu-dev, dnf-family pulls libicu.
// Without ICU the SDK aborts on first run with a globalization error.
func TestGenerate_DotnetInstallsIcu(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"debian_13": "libicu-dev",
		"redhat_10": "libicu",
	}
	for osKey, want := range cases {
		osKey, want := osKey, want
		t.Run(osKey, func(t *testing.T) {
			t.Parallel()
			out := generateOpts(t, image.Options{OS: osKey, Dotnet: "10"})
			if !strings.Contains(out, want) {
				t.Fatalf("%s with --dotnet should install %q\n%s", osKey, want, out)
			}
		})
	}
}

func TestGenerate_PythonInstall(t *testing.T) {
	t.Parallel()
	out := generateOpts(t, image.Options{OS: "debian_13", Python: "3.13"})
	wants := []string{
		"USER user",
		"curl -LsSf https://astral.sh/uv/install.sh | sh",
		`echo 'export PATH="$HOME/.local/bin:$PATH"' >> /home/user/.profile`,
		"/home/user/.local/bin/uv python install 3.13",
		"/home/user/.local/bin/uv python pin --global 3.13",
		"USER root",
	}
	for _, want := range wants {
		if !strings.Contains(out, want) {
			t.Errorf("Python layer missing %q\n%s", want, out)
		}
	}
}

// TestGenerate_ProfilePathPerFamily pins the per-family login-profile
// path: apt-family distros append exports to .profile, dnf-family
// distros append to .bash_profile so Red Hat login shells pick them up.
func TestGenerate_ProfilePathPerFamily(t *testing.T) {
	t.Parallel()
	cases := []struct {
		osKey, profile, banned string
	}{
		{"debian_13", "/home/user/.profile", "/home/user/.bash_profile"},
		{"redhat_10", "/home/user/.bash_profile", "/home/user/.profile "},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.osKey, func(t *testing.T) {
			t.Parallel()
			out := generateOpts(t, image.Options{
				OS: tc.osKey, Python: "3.13", Golang: "1.26", Dotnet: "10",
			})
			if !strings.Contains(out, tc.profile) {
				t.Errorf("%s should append exports to %s\n%s", tc.osKey, tc.profile, out)
			}
			if strings.Contains(out, tc.banned) {
				t.Errorf("%s should not write to %s\n%s", tc.osKey, tc.banned, out)
			}
		})
	}
}

// TestGenerate_PythonInstall_NoSystemBuildDeps pins the fact that the
// uv-based Python install does not pull C build dependencies on either
// family: uv ships prebuilt CPython binaries, so distro-level build
// prerequisites are not needed.
func TestGenerate_PythonInstall_NoSystemBuildDeps(t *testing.T) {
	t.Parallel()
	cases := map[string][]string{
		"debian_13": {"libssl-dev", "libffi-dev", "libreadline-dev", "libsqlite3-dev"},
		"redhat_10": {"openssl-devel", "libffi-devel", "readline-devel", "gdbm-devel", "rpmfind"},
	}
	for osKey, banned := range cases {
		osKey, banned := osKey, banned
		t.Run(osKey, func(t *testing.T) {
			t.Parallel()
			out := generateOpts(t, image.Options{OS: osKey, Python: "3.13"})
			for _, b := range banned {
				if strings.Contains(out, b) {
					t.Errorf("%s Python layer should not pull %q\n%s", osKey, b, out)
				}
			}
		})
	}
}

func TestGenerate_NodeInstall(t *testing.T) {
	t.Parallel()
	out := generateOpts(t, image.Options{OS: "debian_13", Node: "24"})
	wants := []string{
		"USER user",
		"raw.githubusercontent.com/nvm-sh/nvm/v0.40.1/install.sh",
		". /home/user/.nvm/nvm.sh && nvm install 24 && nvm alias default 24",
		"USER root",
	}
	for _, want := range wants {
		if !strings.Contains(out, want) {
			t.Errorf("Node layer missing %q\n%s", want, out)
		}
	}
	if strings.Contains(out, "libatomic") {
		t.Errorf("apt-family Node layer must not pull libatomic (provided by libc6)\n%s", out)
	}
}

// TestGenerate_NodeInstallsLibatomicOnDnf pins the Red Hat-specific
// libatomic install. UBI does not ship libatomic, and recent V8 binaries
// the nvm-managed Node distributes link against it, so prebuilt installs
// fault on first run without the package.
func TestGenerate_NodeInstallsLibatomicOnDnf(t *testing.T) {
	t.Parallel()
	out := generateOpts(t, image.Options{OS: "redhat_10", Node: "24"})
	if !strings.Contains(out, "libatomic") {
		t.Fatalf("redhat_10 with --node should install libatomic\n%s", out)
	}
}

// TestGenerate_ExtrasPosition pins the extras block to its slot —
// after the init script and before the operator key install — so that
// USER user has a valid home and cache invalidation behaves predictably.
func TestGenerate_ExtrasPosition(t *testing.T) {
	t.Parallel()
	out := generateOpts(t, image.Options{
		OS: "debian_13", Python: "3.13", Node: "24",
		Golang: "1.26", Dotnet: "10", Psql: true,
	})
	sections := []string{
		"# Init script",
		"# System packages for the requested toolchains.",
		"# Install Go 1.26",
		"# Install .NET 10",
		"USER user",
		"# Install uv and pin the requested Python version globally.",
		"# Install nvm",
		"USER root",
		"# Install the operator's public key.",
		"EXPOSE 2222",
	}
	prev := -1
	for _, s := range sections {
		i := strings.Index(out, s)
		if i == -1 {
			t.Fatalf("missing section %q\n%s", s, out)
		}
		if i <= prev {
			t.Fatalf("section %q out of order\n%s", s, out)
		}
		prev = i
	}
}

// TestGenerate_UserSwitchOnlyWhenNeeded keeps the USER user/root pair
// off the Dockerfile when neither uv nor nvm is requested, since the
// Go/.NET/psql layers all run as root.
func TestGenerate_UserSwitchOnlyWhenNeeded(t *testing.T) {
	t.Parallel()
	out := generateOpts(t, image.Options{
		OS: "debian_13", Golang: "1.26", Dotnet: "10", Psql: true,
	})
	if strings.Contains(out, "USER user") {
		t.Errorf("USER user should be absent when no home-scoped install is enabled\n%s", out)
	}
}

// TestGenerate_RejectsUnsupportedVersions pins the enum check on each
// optional language toolchain: values outside the documented set fail
// before any Dockerfile is emitted, and the error names both the flag
// and the supported alternatives.
func TestGenerate_RejectsUnsupportedVersions(t *testing.T) {
	t.Parallel()
	cases := []struct {
		label string
		opts  image.Options
		flag  string
		known string
	}{
		{"python", image.Options{OS: "debian_13", Python: "3.10"}, "python", "3.12, 3.13, 3.14, 3.15"},
		{"node", image.Options{OS: "debian_13", Node: "20"}, "node", "24, 25, 26"},
		{"golang", image.Options{OS: "debian_13", Golang: "1.25.0"}, "golang", "1.26, 1.27"},
		{"dotnet", image.Options{OS: "debian_13", Dotnet: "6"}, "dotnet", "8, 10"},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.label, func(t *testing.T) {
			t.Parallel()
			opts := tc.opts
			opts.AuthorizedKey = testKey
			var b bytes.Buffer
			err := image.Generate(&b, opts)
			if err == nil {
				t.Fatalf("Generate must reject unsupported %s version", tc.flag)
			}
			for _, want := range []string{"unsupported " + tc.flag + " version", tc.known} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q should contain %q", err.Error(), want)
				}
			}
			if b.Len() != 0 {
				t.Errorf("Dockerfile must not be written when validation fails; got %d bytes", b.Len())
			}
		})
	}
}

func TestGenerate_UnknownOSIsRejected(t *testing.T) {
	t.Parallel()
	var b bytes.Buffer
	err := image.Generate(&b, image.Options{OS: "freebsd_14", AuthorizedKey: testKey})
	if err == nil {
		t.Fatal("Generate must reject an unknown OS")
	}
	if !strings.Contains(err.Error(), "unsupported os") {
		t.Errorf("error message should explain the problem; got %v", err)
	}
}

func TestGenerate_EmptyKeyIsRejected(t *testing.T) {
	t.Parallel()
	var b bytes.Buffer
	if err := image.Generate(&b, image.Options{OS: "debian_13"}); err == nil {
		t.Fatal("Generate must reject an empty authorized key")
	}
}

// TestGenerate_AdditionalRunSteps pins the builder.additional-run
// layer: each command becomes its own RUN emitted verbatim (as root, no
// bash wrapper), and the block sits last — after the operator-key
// install — so the custom steps run once everything else codebox lays
// down is in place.
func TestGenerate_AdditionalRunSteps(t *testing.T) {
	t.Parallel()
	out := generateOpts(t, image.Options{
		OS:            "debian_13",
		AdditionalRun: []string{"echo $(whoami)"},
	})
	for _, want := range []string{
		"# Custom build steps (builder.additional-run).",
		"RUN echo $(whoami)",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "bash -lc") {
		t.Fatalf("additional-run steps must not be wrapped in a bash login shell:\n%s", out)
	}
	// The custom step follows the operator-key install and precedes
	// EXPOSE, so it is the last build layer before EXPOSE/CMD.
	who := strings.Index(out, "RUN echo $(whoami)")
	key := strings.Index(out, "# Install the operator's public key.")
	expose := strings.Index(out, "EXPOSE 2222")
	if key >= who || who >= expose {
		t.Fatalf("additional-run step must follow the operator key and precede EXPOSE "+
			"(key=%d who=%d expose=%d):\n%s", key, who, expose, out)
	}
}

// TestGenerate_AdditionalRunOmittedByDefault confirms an empty
// AdditionalRun emits no custom-step layer.
func TestGenerate_AdditionalRunOmittedByDefault(t *testing.T) {
	t.Parallel()
	out := generate(t, "debian_13")
	if strings.Contains(out, "builder.additional-run") {
		t.Fatalf("default Dockerfile should not mention custom build steps:\n%s", out)
	}
}

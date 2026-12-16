package ci

// CYAG-30 — the check every rollout runs on a downloaded release, script/verify-release.sh: first
// the signature of checksums.txt, then the checksum of the archive. These tests run the real script
// on a release written in a temporary folder and then altered, the way an attacker or a broken
// mirror would.
//
// The one stand-in is cosign: a real Sigstore signature needs the network and a GitHub OIDC token.
// The stand-in keeps what matters of a signature: its "bundle" records the identity and the issuer
// it was issued to and the SHA-256 of the exact list it signed, and verification fails when any of
// the three differ — a rewritten list, another repository, another tag, another issuer.

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const (
	testVersion = "1.2.3"
	testRepo    = "bussolabs/closeyourit-agent"
	testAsset   = "closeyourit-agent_linux_amd64.tar.gz"
	oidcIssuer  = "https://token.actions.githubusercontent.com"
)

func releaseIdentity(repo, version string) string {
	return "https://github.com/" + repo + "/.github/workflows/release.yml@refs/tags/v" + version
}

// fakeCosign stands in for `cosign verify-blob --bundle B --certificate-identity I
// --certificate-oidc-issuer O BLOB`, and logs each call to FAKE_COSIGN_LOG.
const fakeCosign = `#!/bin/sh
[ -n "${FAKE_COSIGN_LOG:-}" ] && printf '%s\n' "$*" >> "$FAKE_COSIGN_LOG"
[ "$1" = verify-blob ] || { echo "fake cosign: unexpected command $1" >&2; exit 2; }
shift
while [ $# -gt 1 ]; do
  case "$1" in
    --bundle) bundle="$2"; shift 2 ;;
    --certificate-identity) identity="$2"; shift 2 ;;
    --certificate-oidc-issuer) issuer="$2"; shift 2 ;;
    *) echo "fake cosign: unexpected flag $1" >&2; exit 2 ;;
  esac
done
blob="$1"
[ -n "${bundle:-}" ] && [ -n "${identity:-}" ] && [ -n "${issuer:-}" ] || { echo "fake cosign: bundle, identity and issuer are required" >&2; exit 2; }
[ "$identity" = "$(sed -n 's/^identity=//p' "$bundle")" ] || { echo "Error: none of the expected identities matched what was in the certificate" >&2; exit 1; }
[ "$issuer" = "$(sed -n 's/^issuer=//p' "$bundle")" ] || { echo "Error: none of the expected issuers matched what was in the certificate" >&2; exit 1; }
[ "$(sha256sum "$blob" | cut -d' ' -f1)" = "$(sed -n 's/^sha256=//p' "$bundle")" ] || { echo "Error: invalid signature when validating ASN.1 encoded signature" >&2; exit 1; }
echo "Verified OK"
`

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func writeExecutable(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatalf("writing %s: %v", path, err)
	}
}

// fakeBin returns a folder holding the cosign stand-in, to put first in PATH.
func fakeBin(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	writeExecutable(t, filepath.Join(dir, "cosign"), fakeCosign)
	return dir
}

// agentArchive is a tar.gz holding a `closeyourit-agent` that answers --version like the real one.
func agentArchive(t *testing.T, version string) []byte {
	t.Helper()
	binary := []byte("#!/bin/sh\necho \"closeyourit-agent " + version + "\"\n")
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{Name: "closeyourit-agent", Mode: 0o755, Size: int64(len(binary))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(binary); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// writeSignedRelease writes, in dir, the three files of a release as goreleaser publishes them:
// the archive, checksums.txt listing it, and the bundle signing that list for the identity of
// the release workflow of repo on tag v<version>.
func writeSignedRelease(t *testing.T, dir, repo, version string, archive []byte) {
	t.Helper()
	list := fmt.Sprintf("%s  %s\n%s  closeyourit-agent_linux_386.tar.gz\n",
		sha256Hex(archive), testAsset, strings.Repeat("ab", 32))
	bundle := fmt.Sprintf("identity=%s\nissuer=%s\nsha256=%s\n",
		releaseIdentity(repo, version), oidcIssuer, sha256Hex([]byte(list)))
	for name, body := range map[string][]byte{
		testAsset:                     archive,
		"checksums.txt":               []byte(list),
		"checksums.txt.sigstore.json": []byte(bundle),
	} {
		if err := os.WriteFile(filepath.Join(dir, name), body, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

type scriptRun struct {
	exitCode int
	stdout   string
	stderr   string
}

func runVerifier(t *testing.T, env []string, args ...string) scriptRun {
	t.Helper()
	cmd := exec.Command(filepath.Join(repoRoot(t), "script", "verify-release.sh"), args...)
	cmd.Env = append(os.Environ(), env...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	code := 0
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		code = exitErr.ExitCode()
	} else if err != nil {
		t.Fatalf("running verify-release.sh: %v", err)
	}
	return scriptRun{code, stdout.String(), stderr.String()}
}

func pathWith(dir string) string {
	return "PATH=" + dir + string(os.PathListSeparator) + os.Getenv("PATH")
}

func TestVerifierAcceptsASignedReleaseAndPinsTheReleaseWorkflowIdentity(t *testing.T) {
	dir := t.TempDir()
	writeSignedRelease(t, dir, testRepo, testVersion, agentArchive(t, testVersion))
	log := filepath.Join(t.TempDir(), "cosign.log")

	run := runVerifier(t, []string{pathWith(fakeBin(t)), "FAKE_COSIGN_LOG=" + log}, dir, testAsset, testVersion, testRepo)
	if run.exitCode != 0 {
		t.Fatalf("a correctly signed release was refused (exit %d):\n%s", run.exitCode, run.stderr)
	}
	if !strings.Contains(run.stdout, "OK "+testAsset) {
		t.Errorf("no confirmation on success: %q", run.stdout)
	}

	// The identity is the release workflow of that repository on that exact tag: not a pattern.
	calls, err := os.ReadFile(log)
	if err != nil {
		t.Fatalf("cosign was never called: %v", err)
	}
	expected := strings.Join([]string{"verify-blob",
		"--bundle", filepath.Join(dir, "checksums.txt.sigstore.json"),
		"--certificate-identity", releaseIdentity(testRepo, testVersion),
		"--certificate-oidc-issuer", oidcIssuer,
		filepath.Join(dir, "checksums.txt")}, " ")
	if got := strings.TrimSpace(string(calls)); got != expected {
		t.Errorf("cosign called with:\n%s\nexpected:\n%s", got, expected)
	}
}

// AC-1: the archive altered after publishing. The signed list still verifies, the archive does not
// match it: the check stops and says why.
func TestVerifierRefusesAnArchiveAlteredAfterPublishing(t *testing.T) {
	dir := t.TempDir()
	writeSignedRelease(t, dir, testRepo, testVersion, agentArchive(t, testVersion))
	if err := os.WriteFile(filepath.Join(dir, testAsset), agentArchive(t, "6.6.6"), 0o644); err != nil {
		t.Fatal(err)
	}

	run := runVerifier(t, []string{pathWith(fakeBin(t))}, dir, testAsset, testVersion, testRepo)
	if run.exitCode != 1 {
		t.Fatalf("an altered archive was not refused: exit %d\n%s%s", run.exitCode, run.stdout, run.stderr)
	}
	for _, reason := range []string{"REFUSED " + testAsset, "checksum mismatch", "altered after publishing"} {
		if !strings.Contains(run.stderr, reason) {
			t.Errorf("the reason does not say %q:\n%s", reason, run.stderr)
		}
	}
	if strings.Contains(run.stdout, "OK") {
		t.Errorf("success printed for a refused archive: %q", run.stdout)
	}
}

// Whoever can replace the archive can usually replace checksums.txt too. Rewriting the list so it
// matches the altered archive breaks the signature, which is checked first.
func TestVerifierRefusesARewrittenChecksumList(t *testing.T) {
	dir := t.TempDir()
	writeSignedRelease(t, dir, testRepo, testVersion, agentArchive(t, testVersion))
	altered := agentArchive(t, "6.6.6")
	if err := os.WriteFile(filepath.Join(dir, testAsset), altered, 0o644); err != nil {
		t.Fatal(err)
	}
	list := sha256Hex(altered) + "  " + testAsset + "\n"
	if err := os.WriteFile(filepath.Join(dir, "checksums.txt"), []byte(list), 0o644); err != nil {
		t.Fatal(err)
	}

	run := runVerifier(t, []string{pathWith(fakeBin(t))}, dir, testAsset, testVersion, testRepo)
	if run.exitCode != 1 {
		t.Fatalf("a rewritten checksum list was not refused: exit %d\n%s", run.exitCode, run.stderr)
	}
	if !strings.Contains(run.stderr, "signature of checksums.txt does not verify") {
		t.Errorf("the reason does not name the signature:\n%s", run.stderr)
	}
}

// A valid signature by somebody else is not a valid signature: another repository (a fork, the
// public copy for the private fleet), another tag of the same repository (a replayed older
// release), another issuer.
func TestVerifierRefusesASignatureFromAnotherIdentity(t *testing.T) {
	cases := []struct {
		name, signedRepo, signedVersion string
	}{
		{"another repository", "someone/closeyourit-agent", testVersion},
		{"the public copy", "bussolabs/closeyourit-agent-community", testVersion},
		{"another tag", testRepo, "1.2.2"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeSignedRelease(t, dir, tc.signedRepo, tc.signedVersion, agentArchive(t, testVersion))

			run := runVerifier(t, []string{pathWith(fakeBin(t))}, dir, testAsset, testVersion, testRepo)
			if run.exitCode != 1 {
				t.Fatalf("a signature by %s/%s was accepted for %s/%s", tc.signedRepo, tc.signedVersion, testRepo, testVersion)
			}
			if !strings.Contains(run.stderr, "none of the expected identities") {
				t.Errorf("cosign's reason is not shown to the operator:\n%s", run.stderr)
			}
		})
	}

	t.Run("another issuer", func(t *testing.T) {
		dir := t.TempDir()
		writeSignedRelease(t, dir, testRepo, testVersion, agentArchive(t, testVersion))
		bundle := filepath.Join(dir, "checksums.txt.sigstore.json")
		data, _ := os.ReadFile(bundle)
		data = bytes.Replace(data, []byte(oidcIssuer), []byte("https://accounts.google.com"), 1)
		if err := os.WriteFile(bundle, data, 0o644); err != nil {
			t.Fatal(err)
		}
		if run := runVerifier(t, []string{pathWith(fakeBin(t))}, dir, testAsset, testVersion, testRepo); run.exitCode != 1 {
			t.Fatalf("a signature from another issuer was accepted:\n%s", run.stderr)
		}
	})
}

// Releases published before CYAG-30 have no bundle: refused, with no way around it.
func TestVerifierRefusesAReleaseWithoutSignature(t *testing.T) {
	dir := t.TempDir()
	writeSignedRelease(t, dir, testRepo, testVersion, agentArchive(t, testVersion))
	if err := os.Remove(filepath.Join(dir, "checksums.txt.sigstore.json")); err != nil {
		t.Fatal(err)
	}

	run := runVerifier(t, []string{pathWith(fakeBin(t))}, dir, testAsset, testVersion, testRepo)
	if run.exitCode != 1 || !strings.Contains(run.stderr, "checksums.txt.sigstore.json is missing") {
		t.Fatalf("an unsigned release was not refused with its reason: exit %d\n%s", run.exitCode, run.stderr)
	}
}

func TestVerifierRefusesAnArchiveTheSignedListDoesNotName(t *testing.T) {
	dir := t.TempDir()
	writeSignedRelease(t, dir, testRepo, testVersion, agentArchive(t, testVersion))
	other := "closeyourit-agent_linux_arm64.tar.gz"
	if err := os.WriteFile(filepath.Join(dir, other), agentArchive(t, testVersion), 0o644); err != nil {
		t.Fatal(err)
	}

	run := runVerifier(t, []string{pathWith(fakeBin(t))}, dir, other, testVersion, testRepo)
	if run.exitCode != 1 || !strings.Contains(run.stderr, "is not listed in the signed checksums.txt") {
		t.Fatalf("an archive missing from the signed list was not refused: exit %d\n%s", run.exitCode, run.stderr)
	}
}

// R-3: without cosign nothing is verified, so nothing may pass; the message says how to install it.
func TestVerifierStopsWhenCosignIsMissing(t *testing.T) {
	dir := t.TempDir()
	writeSignedRelease(t, dir, testRepo, testVersion, agentArchive(t, testVersion))

	// A PATH holding only bash and cat (the message), so no cosign can be found however the machine
	// running the tests is set up.
	bin := t.TempDir()
	for _, name := range []string{"bash", "cat"} {
		path, err := exec.LookPath(name)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(path, filepath.Join(bin, name)); err != nil {
			t.Fatal(err)
		}
	}
	run := runVerifier(t, []string{"PATH=" + bin}, dir, testAsset, testVersion, testRepo)
	if run.exitCode != 3 {
		t.Fatalf("exit %d without cosign, expected 3:\n%s", run.exitCode, run.stderr)
	}
	for _, hint := range []string{"cosign is not installed", "brew install cosign", "mise install"} {
		if !strings.Contains(run.stderr, hint) {
			t.Errorf("the message does not say %q:\n%s", hint, run.stderr)
		}
	}
}

// The arguments come from workflow inputs and operators: anything that is not a plain version,
// asset or repository name stops before any command uses it.
func TestVerifierRejectsMalformedArguments(t *testing.T) {
	dir := t.TempDir()
	writeSignedRelease(t, dir, testRepo, testVersion, agentArchive(t, testVersion))
	cases := [][]string{
		{dir, testAsset, "1.2.3; rm -rf /", testRepo},
		{dir, testAsset, "v1.2.3", testRepo},
		{dir, "../" + testAsset, testVersion, testRepo},
		{dir, testAsset, testVersion, "not a repo"},
		{dir, testAsset, testVersion},
	}
	for _, args := range cases {
		if run := runVerifier(t, []string{pathWith(fakeBin(t))}, args...); run.exitCode != 2 {
			t.Errorf("arguments %q: exit %d, expected 2", args, run.exitCode)
		}
	}
}

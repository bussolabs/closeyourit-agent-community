package ci

// CYAG-30 — every release signs its checksum list, the public copy included. These tests run in
// both pipelines and, through publish.yml, on the exported public tree after publish/transform.sh:
// there they prove that the public release workflow still has what signing needs.

import (
	"regexp"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

type signConfig struct {
	ID        string   `yaml:"id"`
	Cmd       string   `yaml:"cmd"`
	Artifacts string   `yaml:"artifacts"`
	Signature string   `yaml:"signature"`
	Args      []string `yaml:"args"`
}

func goreleaserSigns(t *testing.T) []signConfig {
	t.Helper()
	var conf struct {
		Checksum struct {
			NameTemplate string `yaml:"name_template"`
		} `yaml:"checksum"`
		Signs []signConfig `yaml:"signs"`
	}
	if err := yaml.Unmarshal(readFile(t, ".goreleaser.yaml"), &conf); err != nil {
		t.Fatalf(".goreleaser.yaml is not valid YAML: %v", err)
	}
	if conf.Checksum.NameTemplate != "checksums.txt" {
		t.Errorf("checksum.name_template = %q: the verifier reads checksums.txt", conf.Checksum.NameTemplate)
	}
	return conf.Signs
}

// The checksum list is signed with cosign, keyless, into the bundle the verifier reads. A `--key`
// would bring back a key to keep and rotate; another file name would leave the verifier, and every
// rollout with it, refusing every release.
func TestTheChecksumListIsSignedKeyless(t *testing.T) {
	var found bool
	for _, s := range goreleaserSigns(t) {
		if s.Artifacts != "checksum" {
			continue
		}
		found = true
		if s.Cmd != "cosign" {
			t.Errorf("the checksum list is signed by %q, expected cosign", s.Cmd)
		}
		if s.Signature != "${artifact}.sigstore.json" {
			t.Errorf("signature = %q: the verifier and the published instructions read checksums.txt.sigstore.json", s.Signature)
		}
		args := strings.Join(s.Args, " ")
		for _, expected := range []string{"sign-blob", "--bundle=${signature}", "${artifact}", "--yes"} {
			if !contains(s.Args, expected) {
				t.Errorf("cosign arguments %q lack %q", args, expected)
			}
		}
		if strings.Contains(args, "--key") {
			t.Errorf("cosign arguments %q use a key: signing must stay keyless", args)
		}
	}
	if !found {
		t.Fatal(".goreleaser.yaml does not sign the checksum list: the release would ship without a signature")
	}
}

// Keyless signing needs the job's OIDC token. Without `id-token: write` cosign gets no certificate
// and the release stops (R-5) — or, with a job-level block that forgets it, never signed at all.
func TestTheReleaseJobMaySign(t *testing.T) {
	j, ok := readWorkflow(t, "release.yml").Jobs["goreleaser"]
	if !ok {
		t.Fatal("release.yml has no goreleaser job")
	}
	if got := j.Permissions["id-token"]; got != "write" {
		t.Errorf("goreleaser job: id-token = %q, expected write: cosign cannot obtain its certificate", got)
	}
	if got := j.Permissions["contents"]; got != "write" {
		t.Errorf("goreleaser job: contents = %q, expected write: the release could not be published", got)
	}
	for _, problem := range defused(j) {
		t.Errorf("goreleaser job: %s", problem)
	}

	// cosign comes from mise.toml, installed by the job's mise step with no restricting arguments.
	if !regexp.MustCompile(`(?m)^cosign\s*=\s*"\d+\.\d+\.\d+"`).Match(readFile(t, "mise.toml")) {
		t.Error("mise.toml does not pin cosign: goreleaser would find no cosign to sign with")
	}
	var installs bool
	for _, s := range j.Steps {
		if strings.HasPrefix(s.Uses, "jdx/mise-action@") {
			installs = true
			if args, set := s.With["install_args"]; set {
				t.Errorf("the goreleaser job installs only %v: cosign from mise.toml would be missing", args)
			}
		}
	}
	if !installs {
		t.Error("the goreleaser job does not install the tools of mise.toml: cosign would be missing")
	}
}

// AC-8: whoever downloads a release can verify it with the published instructions. The README of
// each copy (the overlay one in the public tree) gives the command, with the bundle the release
// publishes and the identity of the release workflow.
func TestThePublishedInstructionsVerifyTheSignature(t *testing.T) {
	readme := string(readFile(t, "README.md"))
	for _, expected := range []string{
		"cosign verify-blob",
		"--bundle checksums.txt.sigstore.json",
		"--certificate-oidc-issuer " + oidcIssuer,
		"/.github/workflows/release.yml@refs/tags/v",
		"sha256sum --check --ignore-missing checksums.txt",
	} {
		if !strings.Contains(readme, expected) {
			t.Errorf("README.md does not tell how to verify a release: %q is missing", expected)
		}
	}
	// The identity in the instructions must be a full one: a regular expression accepting any
	// repository would accept a fork's signature.
	if strings.Contains(readme, "--certificate-identity-regexp") {
		t.Error("README.md verifies with --certificate-identity-regexp: any matching repository would pass")
	}
}

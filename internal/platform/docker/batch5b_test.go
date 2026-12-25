package docker

import (
	"strings"
	"testing"
)

func TestBatch5B_P119_CommentVarIgnoredAndDigestUpdatesYAML(t *testing.T) {
	rawYAML := `# example: ${REQUIRED_IN_COMMENT:?must not trigger}
services:
  app:
    image: nginx:${TAG:-1.25}
`
	_, missing, err := ValidateComposeInterpolated(rawYAML, nil)
	if err != nil {
		t.Fatalf("ValidateComposeInterpolated error: %v", err)
	}
	if len(missing) != 0 {
		t.Fatalf("commented ${VAR:?err} must NOT be reported as missing: %+v", missing)
	}

	// Updating to @sha256: digest MUST rewrite YAML directly, not write sha256:... into .env tag var
	afterYAML, yamlChanged, _, envVar, ok := UpdateServiceImageOrEnv(
		[]byte(rawYAML),
		[]byte("TAG=1.25\n"),
		"app",
		"nginx@sha256:0123456789abcdef",
	)
	if !ok || !yamlChanged || envVar != "" {
		t.Fatalf("expected @sha256: update to rewrite YAML directly: ok=%v yamlChanged=%v envVar=%q", ok, yamlChanged, envVar)
	}
	if !strings.Contains(string(afterYAML), "nginx@sha256:0123456789abcdef") {
		t.Fatalf("expected digest written to YAML, got:\n%s", string(afterYAML))
	}
}

func TestBatch5B_P122_RelocateBareRelativeAndWindowsNormalize(t *testing.T) {
	if got := normalizeComposePosixPath(`C:\docker\app\compose.yaml`); got != "C:/docker/app/compose.yaml" {
		t.Fatalf("expected Windows drive preserved, got %q", got)
	}
	if got := posixDirOf("C:/docker/app/compose.yaml"); got != "C:/docker/app" {
		t.Fatalf("expected Windows parent dir preserved, got %q", got)
	}

	raw := `services:
  web:
    image: nginx:1.25
    env_file:
      - prod.env
      - path: extra/app.env
        required: false
    volumes:
      - type: bind
        source: config/nginx.conf
        target: /etc/nginx/nginx.conf
`
	out := RelocateComposeRelativePaths(raw, "/opt/old-stack", "/opt/new-stack")
	for _, want := range []string{"/opt/old-stack/prod.env", "/opt/old-stack/extra/app.env", "/opt/old-stack/config/nginx.conf"} {
		if !strings.Contains(out, want) {
			t.Fatalf("expected relocated path %q in:\n%s", want, out)
		}
	}
}

func TestBatch5B_P123_P28_AnchorAndFlowImageReplaceAndSplitDigest(t *testing.T) {
	from, tag := splitPullImageAndTag("nas.local:5000/org/app:1.25@sha256:abcdef")
	if from != "nas.local:5000/org/app" || tag != "sha256:abcdef" {
		t.Fatalf("unexpected splitPullImageAndTag: from=%q tag=%q", from, tag)
	}
	if !sameNormalizedImageRef("nginx", "docker.io/library/nginx:latest") {
		t.Fatal("expected normalized latest refs to match")
	}

	anchorYAML := `x-base: &base
  image: nginx:1.24
services:
  web:
    <<: *base
`
	out, ok := ReplaceServiceImageInYAML([]byte(anchorYAML), "web", "nginx:1.27")
	if !ok || !strings.Contains(string(out), "nginx:1.27") {
		t.Fatalf("expected anchor-inherited service image replacement to succeed: ok=%v\n%s", ok, string(out))
	}
}

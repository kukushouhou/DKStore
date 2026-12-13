package docker

import (
	"reflect"
	"strings"
	"testing"
)

func TestExpandComposeEnv_FullSemantics(t *testing.T) {
	env := map[string]string{
		"APP_PORT":    "13000",
		"EMPTY_VAL":   "",
		"JWT_SECRET":  "sec_123456",
		"SPECIAL_DLR": "p$ss",
	}

	got, missing := ExpandComposeEnv("ghcr.io/${IMAGE_REPOSITORY:-kukushouhou/lvyou-device-manager}:${APP_VERSION:-0.1.1}", env)
	if got != "ghcr.io/kukushouhou/lvyou-device-manager:0.1.1" || len(missing) != 0 {
		t.Fatalf("unexpected image expand: got=%q missing=%+v", got, missing)
	}

	// :- 当变量为空字符串时回退默认值；- 当变量已设置为空字符串时保留空字符串
	if v := ExpandEnv("${EMPTY_VAL:-fallback}|${EMPTY_VAL-fallback}|${UNSET-fallback}", env); v != "fallback||fallback" {
		t.Fatalf("unexpected :- vs - behavior: %q", v)
	}

	// $$ 转义字面量 $，且不触发变量替换
	if v := ExpandEnv("price=$$100&$APP_PORT", env); v != "price=$100&13000" {
		t.Fatalf("unexpected $$ behavior: %q", v)
	}

	// 嵌套默认值与 :? 必填变量收集
	got2, missing2 := ExpandComposeEnv("port=${CUSTOM_PORT:-${APP_PORT:-3000}} enc=${ENCRYPTION_KEY:?请在 .env 中设置 ENCRYPTION_KEY} jwt=${JWT_SECRET:?missing}", env)
	if !strings.HasPrefix(got2, "port=13000 enc= jwt=sec_123456") {
		t.Fatalf("unexpected nested/required expand: %q", got2)
	}
	if len(missing2) != 1 || missing2[0].Name != "ENCRYPTION_KEY" || missing2[0].Message != "请在 .env 中设置 ENCRYPTION_KEY" {
		t.Fatalf("expected ENCRYPTION_KEY missing, got %+v", missing2)
	}
}

func TestParseAndMergeDotEnv(t *testing.T) {
	orig := `# Database settings
MYSQL_HOST_PORT=3306 # inline comment
export MYSQL_PASSWORD='p$ss#word with spaces'
DOUBLE_QUOTED="line1\nline2\"ok"
`
	m := ParseDotEnv([]byte(orig))
	if m["MYSQL_HOST_PORT"] != "3306" {
		t.Fatalf("MYSQL_HOST_PORT=%q", m["MYSQL_HOST_PORT"])
	}
	if m["MYSQL_PASSWORD"] != "p$ss#word with spaces" {
		t.Fatalf("MYSQL_PASSWORD=%q", m["MYSQL_PASSWORD"])
	}
	if m["DOUBLE_QUOTED"] != "line1\nline2\"ok" {
		t.Fatalf("DOUBLE_QUOTED=%q", m["DOUBLE_QUOTED"])
	}

	merged := MergeDotEnvBytes([]byte(orig), map[string]string{
		"MYSQL_HOST_PORT": "13306",
		"NEW_SECRET":      "a$b#c",
	})
	mergedStr := string(merged)
	if !strings.Contains(mergedStr, "# Database settings") {
		t.Fatalf("comment lost in MergeDotEnvBytes:\n%s", mergedStr)
	}
	m2 := ParseDotEnv(merged)
	if m2["MYSQL_HOST_PORT"] != "13306" || m2["NEW_SECRET"] != "a$b#c" || m2["MYSQL_PASSWORD"] != "p$ss#word with spaces" {
		t.Fatalf("roundtrip ParseDotEnv mismatch: %+v\nraw:\n%s", m2, mergedStr)
	}
}

func TestSplitComposeColonFields_BraceAndIPv6Aware(t *testing.T) {
	cases := []struct {
		in   string
		want []string
	}{
		{
			"127.0.0.1:${MYSQL_HOST_PORT:-3306}:3306",
			[]string{"127.0.0.1", "${MYSQL_HOST_PORT:-3306}", "3306"},
		},
		{
			"[::1]:${GATEWAY_PORT:-8443}:8443/tcp",
			[]string{"[::1]", "${GATEWAY_PORT:-8443}", "8443/tcp"},
		},
		{
			"${DATA_DIR:-/volume1/docker/lvyou}:/app/data:ro",
			[]string{"${DATA_DIR:-/volume1/docker/lvyou}", "/app/data", "ro"},
		},
	}
	for _, tc := range cases {
		got := SplitComposeColonFields(tc.in)
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("SplitComposeColonFields(%q) = %#v, want %#v", tc.in, got, tc.want)
		}
	}
}

func TestUpdateServiceImageOrEnv_PreservesTagVariable(t *testing.T) {
	yamlRaw := []byte("services:\n  db:\n    image: mysql:8.4\n  app:\n    image: ghcr.io/${IMAGE_REPOSITORY:-kukushouhou/lvyou-device-manager}:${APP_VERSION:-0.1.1}\n")
	envRaw := []byte("APP_PORT=13000\n")

	afterYAML, yamlChanged, afterEnv, varName, ok := UpdateServiceImageOrEnv(
		yamlRaw,
		envRaw,
		"app",
		"ghcr.io/kukushouhou/lvyou-device-manager:0.1.2",
	)
	if !ok || yamlChanged || varName != "APP_VERSION" {
		t.Fatalf("expected .env APP_VERSION update without changing YAML: ok=%v yamlChanged=%v varName=%q", ok, yamlChanged, varName)
	}
	if string(afterYAML) != string(yamlRaw) {
		t.Fatalf("YAML should remain untouched, got:\n%s", string(afterYAML))
	}
	parsedEnv := ParseDotEnv(afterEnv)
	if parsedEnv["APP_VERSION"] != "0.1.2" || parsedEnv["APP_PORT"] != "13000" {
		t.Fatalf("unexpected updated .env: %+v", parsedEnv)
	}

	// 普通非变量 image: 服务仍直接更新 YAML
	afterDBYAML, dbChanged, _, dbVar, ok2 := UpdateServiceImageOrEnv(yamlRaw, envRaw, "db", "mysql:8.4.4")
	if !ok2 || !dbChanged || dbVar != "" || !strings.Contains(string(afterDBYAML), "image: mysql:8.4.4") {
		t.Fatalf("expected direct YAML update for mysql: ok=%v changed=%v yaml=\n%s", ok2, dbChanged, string(afterDBYAML))
	}
}

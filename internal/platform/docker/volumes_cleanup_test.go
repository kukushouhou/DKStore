package docker

import (
	"strings"
	"testing"
)

func TestParseComposeDeclaredResources(t *testing.T) {
	yamlContent := `
services:
  app:
    image: ghcr.io/example/lvyou:${APP_TAG:-1.0}
    volumes:
      - audio-data:/app/storage/audio
      - skin-data:/app/storage/skins:ro
      - ./config:/app/config
      - ${EXT_BACKUP_DIR:-/volume1/docker/public-backup}:/backup:ro
  db:
    image: mysql:8.4
    volumes:
      - type: volume
        source: db-data
        target: /var/lib/mysql
      - shared-ext:/shared

volumes:
  db-data:
  audio-data:
    name: custom_${PROJ_ENV:-prod}_audio
  skin-data:
  shared-ext:
    external: true
`
	env := map[string]string{
		"PROJ_ENV":       "nas",
		"EXT_BACKUP_DIR": "/volume1/docker/nas-backup",
	}
	vols, binds, effProj := ParseComposeDeclaredResources([]byte(yamlContent), "/volume1/docker/LvYou-Manager", "", env)
	if effProj != "LvYou-Manager" {
		t.Fatalf("expected fallback effProj LvYou-Manager, got %q", effProj)
	}

	volByName := make(map[string]ComposeDeclaredVolume)
	for _, v := range vols {
		volByName[v.VolumeName] = v
	}

	if v, ok := volByName["lvyou-manager_db-data"]; !ok || v.External || v.Target != "/var/lib/mysql" {
		t.Fatalf("unexpected db-data volume: %+v (ok=%v)", v, ok)
	}
	if v, ok := volByName["custom_nas_audio"]; !ok || v.External || v.Target != "/app/storage/audio" {
		t.Fatalf("unexpected audio-data volume: %+v (ok=%v)", v, ok)
	}
	if v, ok := volByName["lvyou-manager_skin-data"]; !ok || !v.ReadOnly {
		t.Fatalf("expected skin-data ReadOnly=true, got %+v (ok=%v)", v, ok)
	}
	if v, ok := volByName["shared-ext"]; !ok || !v.External {
		t.Fatalf("expected shared-ext External=true without project prefix, got %+v (ok=%v)", v, ok)
	}

	bindByPath := make(map[string]ComposeDeclaredBind)
	for _, b := range binds {
		bindByPath[b.HostPath] = b
	}
	if b, ok := bindByPath["/volume1/docker/LvYou-Manager/config"]; !ok || b.ReadOnly {
		t.Fatalf("unexpected relative bind: %+v (ok=%v)", b, ok)
	}
	if b, ok := bindByPath["/volume1/docker/nas-backup"]; !ok || !b.ReadOnly {
		t.Fatalf("unexpected expanded ro bind: %+v (ok=%v)", b, ok)
	}
}

func TestBuildSelectiveProjectCleanYAML(t *testing.T) {
	origYAML := []byte(`services:
  app:
    image: lvyou:1.0
    volumes:
      - audio-data:/app/audio
      - skin-data:/app/skins
  db:
    image: mysql:8.4
    volumes:
      - db-data:/var/lib/mysql
volumes:
  db-data:
  audio-data:
  skin-data:
`)

	// 1. 全部非外部卷均被勾选时，无需改写原 YAML
	_, needsPatch := BuildSelectiveProjectCleanYAML(origYAML, "lvyou-device-manager", nil, []string{
		"lvyou-device-manager_db-data",
		"lvyou-device-manager_audio-data",
		"lvyou-device-manager_skin-data",
	})
	if needsPatch {
		t.Fatalf("expected needsPatch=false when all project volumes are selected")
	}

	// 2. 仅勾选部分数据卷（取消勾选 skin-data），并附带一个不在 YAML 中的额外容器卷
	patched, needsPatch := BuildSelectiveProjectCleanYAML(origYAML, "lvyou-device-manager", nil, []string{
		"lvyou-device-manager_db-data",
		"lvyou-device-manager_audio-data",
		"extra_runtime_vol",
	})
	if !needsPatch {
		t.Fatalf("expected needsPatch=true when subset + extra volume selected")
	}

	vols, _, _ := ParseComposeDeclaredResources(patched, "", "lvyou-device-manager", nil)
	volByName := make(map[string]ComposeDeclaredVolume)
	for _, v := range vols {
		volByName[v.VolumeName] = v
	}

	if v := volByName["lvyou-device-manager_db-data"]; v.External || len(v.Services) == 0 {
		t.Fatalf("expected db-data non-external and mounted, got %+v", v)
	}
	if v := volByName["lvyou-device-manager_audio-data"]; v.External || len(v.Services) == 0 {
		t.Fatalf("expected audio-data non-external and mounted, got %+v", v)
	}
	if v, ok := volByName["lvyou-device-manager_skin-data"]; !ok || !v.External {
		t.Fatalf("expected unselected skin-data marked external:true to protect from down --volumes, got %+v (ok=%v)", v, ok)
	}
	if v, ok := volByName["extra_runtime_vol"]; !ok || v.External || len(v.Services) == 0 {
		t.Fatalf("expected extra_runtime_vol added as mounted non-external volume, got %+v (ok=%v)", v, ok)
	}
}

func TestBuildStandaloneVolumeCleanYAML(t *testing.T) {
	out := BuildStandaloneVolumeCleanYAML([]string{"proj_db-data", "proj_audio-data", "proj_db-data"})
	if !strings.Contains(out, `"proj_db-data"`) || !strings.Contains(out, `"proj_audio-data"`) {
		t.Fatalf("unexpected standalone volume clean YAML:\n%s", out)
	}
	vols, _, _ := ParseComposeDeclaredResources([]byte(out), "", "dkstore-vc-1", nil)
	if len(vols) != 2 {
		t.Fatalf("expected 2 deduplicated volumes, got %d: %+v", len(vols), vols)
	}

	keyed := BuildVolumeCleanYAML("alpine:3.22", true, []VolumeCleanSpec{
		{Key: "db-data", VolumeName: "lvyou-device-manager_db-data"},
	})
	if !strings.Contains(keyed, "db-data:/v0") || !strings.Contains(keyed, "network_mode: none") {
		t.Fatalf("unexpected keyed volume clean YAML:\n%s", keyed)
	}
}

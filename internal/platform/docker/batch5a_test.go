package docker

import (
	"testing"

	"github.com/kukushouhou/DKStore/internal/platform"
)

func TestBatch5A_P120_StandaloneConfigModesPortsContainerNet(t *testing.T) {
	// 1. Mount propagation / SELinux mode preserved & Windows drive Binds parsed safely
	vols := extractDockerVolumes([]any{
		map[string]any{
			"Type":        "bind",
			"Source":      "/data/app",
			"Destination": "/app",
			"RW":          false,
			"Mode":        "ro",
			"Propagation": "rslave",
		},
		map[string]any{
			"Type":        "bind",
			"Source":      "/srv/cfg",
			"Destination": "/cfg",
			"RW":          true,
			"Mode":        "rw,z",
		},
	}, nil)
	if len(vols) != 2 || vols[0].Mode != "ro,rslave" || vols[1].Mode != "rw,z" {
		t.Fatalf("expected propagation and SELinux modes preserved, got %+v", vols)
	}

	winVols := extractDockerVolumes(nil, map[string]any{
		"Binds": []any{`C:/data/app:/app:ro,z`},
	})
	if len(winVols) != 1 || winVols[0].HostPath != "C:/data/app" || winVols[0].ContainerPath != "/app" || winVols[0].Mode != "ro,z" {
		t.Fatalf("expected Windows drive Bind parsed intact, got %+v", winVols)
	}

	// 2. Port range expansion + container:* strips conflicting Hostname/Domainname/PortBindings/ExtraHosts
	payload := map[string]any{
		"Hostname":   "myhost",
		"Domainname": "local",
		"HostConfig": map[string]any{
			"ExtraHosts": []any{"a:1.2.3.4"},
		},
	}
	ports := []platform.PortBinding{
		{HostIP: "0.0.0.0", HostPort: "8000-8002", ContainerPort: "9000-9002", Protocol: "tcp"},
	}
	applyStandaloneOverrides(payload, nil, &standaloneOverrides{
		ports:   &ports,
		volumes: &vols,
	})
	hc := payload["HostConfig"].(map[string]any)
	pb := hc["PortBindings"].(map[string]any)
	if len(pb) != 3 || pb["9000/tcp"] == nil || pb["9001/tcp"] == nil || pb["9002/tcp"] == nil {
		t.Fatalf("expected port range expanded into 3 bindings, got %+v", pb)
	}
	binds := hc["Binds"].([]any)
	if len(binds) != 2 || binds[0].(string) != "/data/app:/app:ro,rslave" || binds[1].(string) != "/srv/cfg:/cfg:rw,z" {
		t.Fatalf("expected full mount modes written back to Binds, got %+v", binds)
	}

	nm := "container:vpn"
	hn := "should-be-dropped"
	eh := []string{"foo:1.1.1.1"}
	applyStandaloneOverrides(payload, nil, &standaloneOverrides{
		networkMode: &nm,
		hostname:    &hn,
		extraHosts:  &eh,
	})
	if _, hasPB := hc["PortBindings"]; hasPB {
		t.Fatal("container:* must delete PortBindings")
	}
	if _, hasEP := payload["ExposedPorts"]; hasEP {
		t.Fatal("container:* must delete ExposedPorts")
	}
	if _, hasHN := payload["Hostname"]; hasHN {
		t.Fatal("container:* must delete Hostname")
	}
	if _, hasDN := payload["Domainname"]; hasDN {
		t.Fatal("container:* must delete Domainname")
	}
	if _, hasEH := hc["ExtraHosts"]; hasEH {
		t.Fatal("container:* must delete ExtraHosts")
	}
}

func TestBatch5A_P26_P27_CertsDomainAndNetworkIDResolve(t *testing.T) {
	for _, bad := range []string{"", ".", "..", "a/b", "a\\b", "*.io", "foo bar"} {
		if isSafeRegistryHostForCertsDir(bad) {
			t.Fatalf("expected %q to be rejected by isSafeRegistryHostForCertsDir", bad)
		}
	}
	if !isSafeRegistryHostForCertsDir("ghcr.io") || !isSafeRegistryHostForCertsDir("nas.local:5000") {
		t.Fatal("valid registry hosts should be accepted")
	}

	// NetworkMode containing network ID resolves back to network name
	netName := extractDockerNetworkMode(
		map[string]any{"NetworkMode": "abcdef123456"},
		map[string]any{
			"Networks": map[string]any{
				"my_custom_net": map[string]any{
					"NetworkID": "abcdef1234567890fedcba0987654321",
				},
			},
		},
	)
	if netName != "my_custom_net" {
		t.Fatalf("expected network ID resolved to my_custom_net, got %q", netName)
	}
}

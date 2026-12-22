package platform

import "testing"

func TestIsProtectedHostPath(t *testing.T) {
	protectedCases := []string{
		"",
		"relative/path",
		"/",
		"///",
		"C:/",
		"d:\\",
	}
	for _, tc := range protectedCases {
		if !IsProtectedHostPath(tc) {
			t.Errorf("expected path %q to be protected, got false", tc)
		}
	}

	allowedCases := []string{
		"/opt/portainer",
		"/opt/docker/portainer/data",
		"/volume1/docker/immich",
		"/volume1/video",
		"/vol1/1000/docker/immich",
		"/mnt/sda1/docker/jellyfin/config",
		"/home/admin/docker/myapp",
		"/srv/myapp/data",
		"C:/dkstore/data",
	}
	for _, tc := range allowedCases {
		if IsProtectedHostPath(tc) {
			t.Errorf("expected path %q to be allowed, got protected=true", tc)
		}
	}
}

func TestIsSubPathOrSame(t *testing.T) {
	if !IsSubPathOrSame("/vol1/1000/docker/immich", "/vol1/1000/docker/immich") {
		t.Fatal("expected exact match to return true")
	}
	if !IsSubPathOrSame("/vol1/1000/docker/immich/", "/vol1/1000/docker/immich/pgdata") {
		t.Fatal("expected child directory to return true")
	}
	if IsSubPathOrSame("/vol1/1000/docker/immich", "/vol1/1000/docker/immich-bak") {
		t.Fatal("expected sibling prefix directory to return false")
	}
}

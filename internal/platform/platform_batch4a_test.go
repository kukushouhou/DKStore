package platform

import "testing"

func TestBatch4A_P111_MetaKeyLoopbackAndWindowsPaths(t *testing.T) {
	// 1. ContainerMetaKey must not special-case service name "main"
	if got := ContainerMetaKey("local/compose/app", "main", "app-main-1"); got != "local/compose/app/svc/main" {
		t.Fatalf("expected /svc/main, got %q", got)
	}

	// 2. isLoopbackIP must filter 127.0.0.2 and IPv4-mapped IPv6 loopback
	ports := FilterAndSortWebPorts([]PortBinding{
		{HostIP: "127.0.0.2", HostPort: "8080", ContainerPort: "80", Protocol: "tcp"},
		{HostIP: "::ffff:127.0.0.1", HostPort: "8081", ContainerPort: "80", Protocol: "tcp"},
		{HostIP: "0.0.0.0", HostPort: "8090", ContainerPort: "80", Protocol: "tcp"},
	})
	if len(ports) != 1 || ports[0].HostPort != "8090" {
		t.Fatalf("expected only 8090 to remain, got %+v", ports)
	}

	// 3. NormalizeHostPath rejects non-letter drive prefix
	if got := NormalizeHostPath("1:/docker/app"); got != "" {
		t.Fatalf("expected non-letter drive to be rejected, got %q", got)
	}

	// 4. IsSubPathOrSame is case-insensitive for Windows drive paths
	if !IsSubPathOrSame("C:/Docker/App", "c:/docker/app/data") {
		t.Fatal("expected case-insensitive match for Windows drive paths")
	}
}

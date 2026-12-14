package platform

import "testing"

func TestFilterAndSortWebPorts_DropsLoopbackAndNonWebPorts(t *testing.T) {
	in := []PortBinding{
		{HostIP: "127.0.0.1", HostPort: "13306", ContainerPort: "3306", Protocol: "tcp"},
		{HostIP: "[::1]", HostPort: "18080", ContainerPort: "8080", Protocol: "tcp"},
		{HostIP: "0.0.0.0", HostPort: "13307", ContainerPort: "3306", Protocol: "tcp"},
		{HostIP: "0.0.0.0", HostPort: "6379", ContainerPort: "6379", Protocol: "tcp"},
		{HostIP: "0.0.0.0", HostPort: "5432", ContainerPort: "5432", Protocol: "tcp"},
		{HostIP: "0.0.0.0", HostPort: "2222", ContainerPort: "22", Protocol: "tcp"},
		{HostIP: "0.0.0.0", HostPort: "3888", ContainerPort: "3888", Protocol: "udp"},
	}
	if got := FilterAndSortWebPorts(in); len(got) != 0 {
		t.Fatalf("expected all loopback, UDP, and non-web DB/SSH ports to be dropped, got %+v", got)
	}
}

func TestFilterAndSortWebPorts_KeepsWebPortsInMixedContainer(t *testing.T) {
	in := []PortBinding{
		{HostIP: "0.0.0.0", HostPort: "5672", ContainerPort: "5672", Protocol: "tcp"},
		{HostIP: "0.0.0.0", HostPort: "15672", ContainerPort: "15672", Protocol: "tcp"},
		{HostIP: "127.0.0.1", HostPort: "9000", ContainerPort: "9000", Protocol: "tcp"},
		{HostIP: "0.0.0.0", HostPort: "9000", ContainerPort: "9000", Protocol: "tcp"},
		{HostIP: "0.0.0.0", HostPort: "3888", ContainerPort: "3888", Protocol: "tcp"},
		{HostIP: "0.0.0.0", HostPort: "8080", ContainerPort: "80", Protocol: "tcp"},
	}
	got := FilterAndSortWebPorts(in)
	if len(got) != 4 {
		t.Fatalf("expected 4 web ports, got %+v", got)
	}
	// 8080:80, 9000:9000, 15672:15672 均为 preferredWebPortSet，按端口号升序排在普通端口 3888 之前
	wantOrder := []string{"8080", "9000", "15672", "3888"}
	for i, want := range wantOrder {
		if got[i].HostPort != want {
			t.Fatalf("port[%d] = %s, want %s (full=%+v)", i, got[i].HostPort, want, got)
		}
	}
}

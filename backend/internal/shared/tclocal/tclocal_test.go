package tclocal

import (
	"testing"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
	"github.com/testcontainers/testcontainers-go"
)

func TestApply_BindsExposedPortsToLoopback(t *testing.T) {
	t.Setenv(RunEnv, "")
	req := Request(testcontainers.GenericContainerRequest{
		ContainerRequest: testcontainers.ContainerRequest{ExposedPorts: []string{"6379/tcp"}},
	})
	hc := &container.HostConfig{}
	req.HostConfigModifier(hc)

	bs := hc.PortBindings[network.MustParsePort("6379/tcp")]
	if len(bs) != 1 || bs[0].HostIP.String() != "127.0.0.1" || bs[0].HostPort != "0" {
		t.Fatalf("binding = %+v, want 127.0.0.1:0", bs)
	}
	if _, ok := req.Labels[RunLabel]; ok {
		t.Fatalf("label %s set although %s is empty", RunLabel, RunEnv)
	}
}

// postgres.Run setzt ExposedPorts erst in seinen eigenen Optionen — der Helfer
// muss die Ports beim Anlegen lesen, nicht beim Anwenden der Option.
func TestLoopback_ReadsPortsLazily(t *testing.T) {
	req := &testcontainers.GenericContainerRequest{}
	if err := Loopback()(req); err != nil {
		t.Fatal(err)
	}
	req.ExposedPorts = []string{"5432/tcp"}
	hc := &container.HostConfig{}
	req.HostConfigModifier(hc)
	bs := hc.PortBindings[network.MustParsePort("5432/tcp")]
	if len(bs) != 1 || bs[0].HostIP.String() != "127.0.0.1" {
		t.Fatalf("binding = %+v, want 127.0.0.1", bs)
	}
}

func TestApply_ChainsExistingModifierAndFixesItsBindings(t *testing.T) {
	called := false
	req := Request(testcontainers.GenericContainerRequest{
		ContainerRequest: testcontainers.ContainerRequest{
			ExposedPorts: []string{"8025/tcp"},
			HostConfigModifier: func(hc *container.HostConfig) {
				called = true
				// Eine Bindung ohne Adresse (= 0.0.0.0) aus einem fremden Modifier.
				hc.PortBindings = network.PortMap{
					network.MustParsePort("1025/tcp"): {{HostPort: "0"}},
				}
			},
		},
	})
	hc := &container.HostConfig{}
	req.HostConfigModifier(hc)
	if !called {
		t.Fatal("existing HostConfigModifier was dropped")
	}
	for p, bs := range hc.PortBindings {
		for _, b := range bs {
			if b.HostIP.String() != "127.0.0.1" {
				t.Fatalf("port %s bound to %v, want 127.0.0.1", p, b.HostIP)
			}
		}
	}
	if len(hc.PortBindings) != 2 {
		t.Fatalf("bindings = %v, want 1025 and 8025", hc.PortBindings)
	}
}

func TestApply_SetsRunLabelFromEnv(t *testing.T) {
	t.Setenv(RunEnv, "123-1-integration")
	req := Request(testcontainers.GenericContainerRequest{})
	if got := req.Labels[RunLabel]; got != "123-1-integration" {
		t.Fatalf("label = %q", got)
	}
}

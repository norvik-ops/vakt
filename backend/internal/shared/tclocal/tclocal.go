// Package tclocal haelt testcontainers-Container vom Netz fern: jeder
// veroeffentlichte Port bindet an 127.0.0.1 statt an 0.0.0.0.
//
// Warum (ADR-0099, 2026-12-10): Die PR-CI laeuft auf den self-hosted Runnern
// des Produktionsservers. Docker veroeffentlicht Ports an ufw vorbei; ein
// testcontainers-Postgres mit bekanntem Passwort waere fuer die Dauer eines
// Tests aus dem Internet erreichbar. testcontainers-go (v0.42) kennt keine
// zentrale Einstellung fuer die Bind-Adresse, deshalb muss jeder Container-
// Aufbau diesen Helfer nutzen. scripts/check_ci_port_bindings.py erzwingt das.
//
// Zweite Aufgabe: Ist VAKT_CI_RUN gesetzt (nur in CI), bekommt jeder Container
// das Label vakt.ci.run=<Wert>. CI schaltet den Ryuk-Reaper ab (sein Port waere
// ebenfalls offen, und Ryuk loescht auf Zuruf beliebige Container per Label) und
// raeumt stattdessen genau die Container mit diesem Label ab.
//
// Was der Helfer NICHT tut: Er ersetzt keinen eigenen HostConfigModifier, er
// haengt sich dahinter. Ohne eigenen Modifier setzt testcontainers sonst einen
// Default, der veraltete Request-Felder (Binds, Privileged, ShmSize …) in die
// HostConfig kopiert — diese Felder nutzt im Repo kein Test (geprueft
// 2026-12-10); wer sie braucht, setzt sie im eigenen Modifier.
package tclocal

import (
	"net/netip"
	"os"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
	"github.com/testcontainers/testcontainers-go"
)

// RunLabel ist das Label, ueber das CI die Container eines Laufs abraeumt.
const RunLabel = "vakt.ci.run"

// RunEnv ist die Umgebungsvariable, aus der der Label-Wert kommt.
const RunEnv = "VAKT_CI_RUN"

var loopback = netip.MustParseAddr("127.0.0.1")

// Loopback ist die Option fuer Modul-Aufrufe wie postgres.Run(ctx, img, …,
// tclocal.Loopback()).
func Loopback() testcontainers.CustomizeRequestOption {
	return func(req *testcontainers.GenericContainerRequest) error {
		Apply(req)
		return nil
	}
}

// Request gibt req mit Loopback-Bindung zurueck — fuer
// testcontainers.GenericContainer(ctx, tclocal.Request(req)).
func Request(req testcontainers.GenericContainerRequest) testcontainers.GenericContainerRequest {
	Apply(&req)
	return req
}

// Apply veraendert req an Ort und Stelle.
func Apply(req *testcontainers.GenericContainerRequest) {
	prev := req.HostConfigModifier
	// ExposedPorts wird erst beim Anlegen gelesen: postgres.Run setzt den Port
	// selbst, spaetere Optionen koennen weitere hinzufuegen.
	r := req
	req.HostConfigModifier = func(hc *container.HostConfig) {
		if prev != nil {
			prev(hc)
		}
		BindLoopback(hc, r.ExposedPorts)
	}
	if v := os.Getenv(RunEnv); v != "" {
		if req.Labels == nil {
			req.Labels = map[string]string{}
		}
		req.Labels[RunLabel] = v
	}
}

// BindLoopback setzt fuer jeden Port aus specs eine Bindung 127.0.0.1:<frei>.
// Vorhandene Bindungen bekommen 127.0.0.1, wenn sie keine Adresse tragen.
// Unlesbare Specs ueberspringt es; testcontainers lehnt sie danach ohnehin ab.
func BindLoopback(hc *container.HostConfig, specs []string) {
	if hc.PortBindings == nil {
		hc.PortBindings = network.PortMap{}
	}
	for _, s := range specs {
		pr, err := network.ParsePortRange(s)
		if err != nil {
			continue
		}
		for p := range pr.All() {
			bs := hc.PortBindings[p]
			if len(bs) == 0 {
				hc.PortBindings[p] = []network.PortBinding{{HostIP: loopback, HostPort: "0"}}
				continue
			}
			for i := range bs {
				if !bs[i].HostIP.IsValid() || bs[i].HostIP.IsUnspecified() {
					bs[i].HostIP = loopback
				}
			}
		}
	}
	// Bindungen ohne Adresse, die nicht ueber specs kamen, ebenfalls einfangen.
	for p, bs := range hc.PortBindings {
		for i := range bs {
			if !bs[i].HostIP.IsValid() || bs[i].HostIP.IsUnspecified() {
				bs[i].HostIP = loopback
			}
		}
		hc.PortBindings[p] = bs
	}
}

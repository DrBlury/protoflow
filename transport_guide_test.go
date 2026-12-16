package protoflow_test

import (
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/drblury/protoflow"
	"github.com/drblury/protoflow/transport"
)

// Guard the published flags against drift. Capabilities are declarations,
// separate from the broker-specific behavior tested by the integration suite.
func TestTransportGuideMatchesRegistry(t *testing.T) {
	guide, err := os.ReadFile("docs/transport-capabilities.md")
	if err != nil {
		t.Fatal(err)
	}
	lf := strings.ReplaceAll(string(guide), "\r\n", "\n")
	_, table, found := strings.Cut(lf, "<!-- transport flags -->\n")
	table, _, end := strings.Cut(table, "\n<!-- end transport flags -->")
	if !found || !end {
		t.Fatal("missing transport comparison table in docs/transport-capabilities.md")
	}

	rows := []string{
		"| Transport | Delay | Native DLQ | Ordering | Ack | Nack | Priority | Partitioning | Batching | Tracing |",
		"| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |",
	}
	for _, name := range transport.DefaultRegistry.Names() {
		caps := protoflow.GetCapabilities(name)
		if caps.Name != name {
			// Each alias must point at a documented transport with the same flags.
			if !transport.DefaultRegistry.Has(caps.Name) || caps != protoflow.GetCapabilities(caps.Name) {
				t.Fatalf("invalid capability alias %q -> %q", name, caps.Name)
			}
			continue
		}
		cols := []string{name}
		for _, has := range []bool{caps.SupportsDelay, caps.SupportsNativeDLQ, caps.SupportsOrdering,
			caps.SupportsAck, caps.SupportsNack, caps.SupportsPriority, caps.SupportsPartitioning,
			caps.SupportsBatching, caps.SupportsTracing} {
			value := "no"
			if has {
				value = "yes"
			}
			cols = append(cols, value)
		}
		rows = append(rows, "| "+strings.Join(cols, " | ")+" |")
	}
	if want := strings.Join(rows, "\n"); strings.TrimSpace(table) != want {
		t.Fatalf("transport flags changed. Review the guide against the implementation. Registry output:\n%s", want)
	}
}

func ExampleGetCapabilities() {
	caps := protoflow.GetCapabilities("postgres")
	fmt.Println(caps.SupportsDelay, caps.SupportsNativeDLQ)
	fmt.Println(caps.SupportsOrdering, caps.SupportsPriority)
	// Output:
	// true true
	// false false
}

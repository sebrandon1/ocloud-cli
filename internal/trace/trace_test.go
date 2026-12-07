package trace

import (
	"bytes"
	"strings"
	"sync"
	"testing"
)

func TestCollapser(t *testing.T) {
	var b bytes.Buffer
	c := NewCollapser(&b)
	for range 3 {
		c.Line("→ get pods -n example")
	}
	c.Flush()
	if got, want := b.String(), "→ get pods -n example\n→ get pods -n example (x3)\n"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	b.Reset()
	c.Flush()
	if b.Len() != 0 {
		t.Errorf("second flush wrote %q", b.String())
	}
}

func TestCollapserTwoRepeatsAreNotCounted(t *testing.T) {
	var b bytes.Buffer
	c := NewCollapser(&b)
	c.Line("a")
	c.Line("a")
	c.Flush()
	if got := b.String(); got != "a\n" {
		t.Errorf("got %q", got)
	}
}

func TestCollapserWritesADifferentLine(t *testing.T) {
	var b bytes.Buffer
	c := NewCollapser(&b)
	c.Line("a")
	c.Line("a")
	c.Line("a")
	c.Line("b")
	c.Flush()
	// The run of "a" ends when "b" starts, so the count is written before "b".
	if got, want := b.String(), "a\na (x3)\nb\n"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestCollapserIgnoresEmpty(t *testing.T) {
	var b bytes.Buffer
	c := NewCollapser(&b)
	c.Line("")
	c.Line("")
	c.Flush()
	if b.Len() != 0 {
		t.Errorf("wrote %q", b.String())
	}
}

func TestCollapserConcurrent(t *testing.T) {
	var b bytes.Buffer
	c := NewCollapser(&b)
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 100 {
				c.Line("x")
			}
		}()
	}
	wg.Wait()
	c.Flush()
	if got := b.String(); got != "x\nx (x800)\n" {
		t.Errorf("got %q", got)
	}
}

func TestSink(t *testing.T) {
	t.Cleanup(Disable)
	var b bytes.Buffer
	if Enabled() {
		t.Fatal("tracing should start off")
	}
	Enable(&b)
	if !Enabled() {
		t.Fatal("Enable did not turn tracing on")
	}
	Line("")
	Line("→ get pods")
	Flush()
	if got := b.String(); got != "→ get pods\n" {
		t.Errorf("got %q", got)
	}
	Disable()
	if Enabled() {
		t.Error("Disable did not turn tracing off")
	}
	Line("after disable")
	if strings.Contains(b.String(), "after disable") {
		t.Errorf("a disabled sink wrote %q", b.String())
	}
}

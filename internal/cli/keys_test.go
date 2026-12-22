// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package cli

import (
	"testing"
	"time"
)

func TestLoneEscapeStartsOnceKeepsAndClears(t *testing.T) {
	var e loneEscape
	if !e.deadline().IsZero() || e.expired() {
		t.Fatal("zero loneEscape waits or expired")
	}
	e.keep(time.Hour)
	first := e.deadline()
	if first.IsZero() || e.expired() {
		t.Fatalf("after keep: deadline %v, expired %v", first, e.expired())
	}
	e.keep(time.Minute)
	if !e.deadline().Equal(first.Add(-59 * time.Minute)) {
		t.Errorf("keep moved start from %v to %v while bytes arrived", first, e.deadline())
	}
	e.clear()
	e.keep(-time.Hour)
	if !e.expired() {
		t.Error("not expired after its wait")
	}
	e.clear()
	if e.expired() || !e.deadline().IsZero() {
		t.Error("clear left a wait")
	}
}

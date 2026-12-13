package session

import (
	"testing"
	"time"

	"tickd/internal/clock"
)

func TestCreateGetDelete(t *testing.T) {
	clk := &clock.Fake{T: time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)}
	m := NewManager(clk)
	s, err := m.Create("admin")
	if err != nil {
		t.Fatal(err)
	}
	if s.ID == "" || s.CSRF == "" || s.Role != "admin" {
		t.Fatalf("session = %+v", s)
	}
	got, ok := m.Get(s.ID)
	if !ok || got.CSRF != s.CSRF || got.Role != s.Role {
		t.Fatalf("get = %+v ok=%v", got, ok)
	}
	clk.Advance(IdleTimeout)
	if _, ok := m.Get(s.ID); ok {
		t.Fatal("idle session should expire")
	}
	m.Delete(s.ID)
	if _, ok := m.Get(s.ID); ok {
		t.Fatal("deleted session should be gone")
	}
}

func TestAbsoluteTimeout(t *testing.T) {
	clk := &clock.Fake{T: time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)}
	m := NewManager(clk)
	s, err := m.Create("operator")
	if err != nil {
		t.Fatal(err)
	}
	step := IdleTimeout - time.Minute
	for elapsed := time.Duration(0); elapsed+step < AbsoluteTimeout; elapsed += step {
		clk.Advance(step)
		if _, ok := m.Get(s.ID); !ok {
			t.Fatal("session expired too early")
		}
	}
	clk.Advance(time.Hour)
	if _, ok := m.Get(s.ID); ok {
		t.Fatal("absolute timeout not enforced")
	}
}

func TestManagerLen(t *testing.T) {
	clk := &clock.Fake{T: time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)}
	m := NewManager(clk)
	for i := 0; i < 3; i++ {
		if _, err := m.Create("admin"); err != nil {
			t.Fatal(err)
		}
	}
	if m.Len() != 3 {
		t.Fatalf("len = %d", m.Len())
	}
}

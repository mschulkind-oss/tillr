package restart

import (
	"context"
	"testing"
)

func TestNewRestarterRequiresCheckCallback(t *testing.T) {
	if _, err := NewRestarter(Restarter{Role: RoleDrain}); err == nil {
		t.Fatal("NewRestarter with nil Check succeeded, want error")
	}
	rs, err := NewRestarter(Restarter{
		Role:  RoleDrain,
		Check: func(context.Context, string) error { return nil },
	})
	if err != nil {
		t.Fatalf("NewRestarter with Check: %v", err)
	}
	if rs == nil {
		t.Fatal("NewRestarter returned nil")
	}

	unchecked := &Restarter{Role: RoleDrain}
	if _, _, err := unchecked.Settle(context.Background()); err == nil {
		t.Fatal("Settle with nil Check succeeded, want error")
	}
	if err := unchecked.Replace(context.Background(), Request{ID: "r1"}, nil, nil); err == nil {
		t.Fatal("Replace with nil Check succeeded, want error")
	}
}

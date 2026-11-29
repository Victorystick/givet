package petclinic

import (
	"context"
	"errors"
	"testing"

	"github.com/victorystick/givet"
)

func TestBalanceWarningPolicy(t *testing.T) {
	invoices, fetched := givet.NewLazy(OverdueInvoices(overdue[10]), nil)
	got, err := balanceWarningPolicy(context.Background(), balanceWarningIn{S: staff[102], Overdue: invoices})
	if err != nil || got.Show {
		t.Errorf("nurse: got %+v, %v; want not shown", got, err)
	}
	if fetched() {
		t.Error("nurse: fetched invoices")
	}

	none, _ := givet.NewLazy(OverdueInvoices(nil), nil)
	got, err = balanceWarningPolicy(context.Background(), balanceWarningIn{S: staff[103], Overdue: none})
	if err != nil || got.Show || got.AmountDueCents.IsSet() {
		t.Errorf("reception, nothing overdue: got %+v, %v; want not shown", got, err)
	}

	down := errors.New("billing service unavailable")
	failing, _ := givet.NewLazy(OverdueInvoices(nil), down)
	if _, err := balanceWarningPolicy(context.Background(), balanceWarningIn{S: staff[103], Overdue: failing}); !errors.Is(err, down) {
		t.Errorf("reception, billing down: err = %v, want %v", err, down)
	}
}

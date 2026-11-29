package petclinic

import (
	"context"

	"github.com/victorystick/givet"
	"github.com/victorystick/givet/examples/petclinic/api"
)

type balanceWarningIn struct {
	S       Staff
	Overdue givet.Lazy[OverdueInvoices] // read only for reception
}

// balanceWarningPolicy decides whether to warn about the owner's overdue
// invoices. Only reception handles billing, so for anyone else the
// invoices aren't fetched at all.
func balanceWarningPolicy(_ context.Context, in balanceWarningIn) (api.BalanceWarningPolicy, error) {
	if in.S.Role != Reception {
		return api.BalanceWarningPolicy{}, nil
	}
	overdue, err := in.Overdue.Get()
	if err != nil || len(overdue) == 0 {
		return api.BalanceWarningPolicy{}, err
	}
	var total int64
	oldest := overdue[0].Due
	for _, inv := range overdue {
		total += inv.AmountCents
		if inv.Due.Before(oldest) {
			oldest = inv.Due
		}
	}
	res := api.BalanceWarningPolicy{Show: true}
	res.AmountDueCents.SetTo(total)
	res.OverdueSince.SetTo(oldest)
	return res, nil
}

package petclinic

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/victorystick/givet"
	"github.com/victorystick/givet/examples/petclinic/api"
)

// allPolicies is every policy name the server knows, sorted.
var allPolicies = slices.Sorted(maps.Keys(petPolicies))

func getPolicies(t *testing.T, b Backends, pet PetID, who StaffID, names ...string) *api.PetPoliciesResponse {
	t.Helper()
	res, err := newClient(t, b).GetPetPolicies(context.Background(), api.GetPetPoliciesParams{
		PetId:    int64(pet),
		Names:    names,
		XStaffID: int64(who),
	})
	if err != nil {
		t.Fatal(err)
	}
	checkAccounted(t, names, res)
	return res
}

// checkAccounted checks the response's promise: each requested name is in
// exactly one of policies, errors and unknown.
func checkAccounted(t *testing.T, names []string, res *api.PetPoliciesResponse) {
	t.Helper()
	set := setPolicies(&res.Policies)
	failed := res.Errors.Or(nil)
	for _, name := range names {
		n := 0
		if set[name] {
			n++
		}
		if _, ok := failed[name]; ok {
			n++
		}
		if slices.Contains(res.Unknown, name) {
			n++
		}
		if n != 1 {
			t.Errorf("%q is in %d of policies, errors and unknown, want 1", name, n)
		}
	}
}

// setPolicies returns whether each field of p is set, by its JSON name.
func setPolicies(p *api.PetPolicies) map[string]bool {
	set := map[string]bool{}
	v := reflect.ValueOf(p).Elem()
	for i := range v.NumField() {
		name, _, _ := strings.Cut(v.Type().Field(i).Tag.Get("json"), ",")
		set[name] = v.Field(i).Interface().(interface{ IsSet() bool }).IsSet()
	}
	return set
}

// TestPetPoliciesTable checks that every policy in the spec has an entry
// in petPolicies, and that every entry is in the spec.
func TestPetPoliciesTable(t *testing.T) {
	inSpec := slices.Sorted(maps.Keys(setPolicies(&api.PetPolicies{})))
	if !slices.Equal(inSpec, allPolicies) {
		t.Errorf("the spec's policies are %v, but petPolicies has %v", inSpec, allPolicies)
	}
}

// Every policy at once, for reception, who gets every node evaluated:
// both policies share Staff, and the Lazy invoices are fetched. CI runs
// tests with -race, so this test also catches a policy that modifies a
// value it shares with another.
func TestPetPoliciesForReception(t *testing.T) {
	b := &fakeBackends{}
	res := getPolicies(t, b, 1, 103, allPolicies...)

	if m, ok := res.Policies.MedicalRecord.Get(); !ok || m.View || m.Edit {
		t.Errorf("medicalRecord = %+v, want no access", res.Policies.MedicalRecord)
	}
	w, ok := res.Policies.BalanceWarning.Get()
	if !ok || !w.Show || w.AmountDueCents.Or(0) != 6500 || !w.OverdueSince.Or(octDay(1)).Equal(octDay(15)) {
		t.Errorf("balanceWarning = %+v, want 6500 overdue since Oct 15", res.Policies.BalanceWarning)
	}
	for _, name := range []string{"Staff", "Pet", "OverdueInvoices"} {
		if n := b.calls[name]; n != 1 {
			t.Errorf("%s called %d times, want 1", name, n)
		}
	}
}

func TestPetPoliciesForVet(t *testing.T) {
	b := &fakeBackends{}
	res := getPolicies(t, b, 1, 100, allPolicies...)

	if m, _ := res.Policies.MedicalRecord.Get(); !m.View || !m.Edit {
		t.Errorf("medicalRecord = %+v, want view and edit", res.Policies.MedicalRecord)
	}
	if w, ok := res.Policies.BalanceWarning.Get(); !ok || w.Show {
		t.Errorf("balanceWarning = %+v, want it decided as not shown", res.Policies.BalanceWarning)
	}
	if b.calls["OverdueInvoices"] != 0 {
		t.Error("fetched invoices for a vet, who isn't warned about them")
	}
}

func TestPetPoliciesOnlyRequested(t *testing.T) {
	b := &fakeBackends{}
	res := getPolicies(t, b, 1, 103, "medicalRecord", "medicalRecord", "frobnicate", "frobnicate")

	if res.Policies.BalanceWarning.IsSet() {
		t.Error("balanceWarning set, although it wasn't requested")
	}
	if b.calls["OverdueInvoices"] != 0 {
		t.Error("fetched invoices, although balanceWarning wasn't requested")
	}
	if !slices.Equal(res.Unknown, []string{"frobnicate"}) {
		t.Errorf("unknown = %q, want [frobnicate] once", res.Unknown)
	}
}

// With billing down, only the policy that needs it fails.
func TestPetPoliciesWithBillingDown(t *testing.T) {
	res := getPolicies(t, &fakeBackends{billingDown: true}, 1, 103, allPolicies...)

	if e := res.Errors.Or(nil)["balanceWarning"]; e.Code != codeInternal || e.Message.IsSet() {
		t.Errorf("balanceWarning error = %+v, want internal with no message", e)
	}
	if !res.Policies.MedicalRecord.IsSet() {
		t.Error("medicalRecord failed, although it doesn't need billing")
	}
}

// For an unknown pet, a policy fails only if it needs the pet. A vet's
// balanceWarning doesn't, since it never reads the owner's invoices.
func TestPetPoliciesForUnknownPet(t *testing.T) {
	res := getPolicies(t, &fakeBackends{}, 404, 100, allPolicies...)

	if e := res.Errors.Or(nil)["medicalRecord"]; e.Code != codeNotFound {
		t.Errorf("medicalRecord error = %+v, want not_found", e)
	}
	if !res.Policies.BalanceWarning.IsSet() {
		t.Error("balanceWarning failed, although a vet's doesn't need the pet")
	}
}

func TestPetPoliciesRequiresNames(t *testing.T) {
	srv, err := NewServer(&fakeBackends{}, Telemetry{})
	if err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{"", "?names="} {
		req := httptest.NewRequest("GET", "/pets/1/policies"+query, nil)
		req.Header.Set("X-Staff-Id", "100")
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%q: status = %d, want 400", query, rec.Code)
		}
	}
}

// The policies' rules, tested by calling them directly.

func TestMedicalRecordPolicy(t *testing.T) {
	tests := []struct {
		who        StaffID
		view, edit bool
	}{
		{100, true, true},   // a vet at the pet's clinic
		{101, true, false},  // a vet at another clinic
		{102, true, false},  // a nurse
		{103, false, false}, // reception
	}
	for _, tt := range tests {
		got, err := medicalRecordPolicy(context.Background(), medicalRecordIn{S: staff[tt.who], P: pets[1]})
		if err != nil || got.View != tt.view || got.Edit != tt.edit {
			t.Errorf("%s (%s): got %+v, %v; want view %v, edit %v",
				staff[tt.who].Name, staff[tt.who].Role, got, err, tt.view, tt.edit)
		}
	}
}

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

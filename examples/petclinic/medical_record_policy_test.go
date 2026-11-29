package petclinic

import (
	"context"
	"testing"
)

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

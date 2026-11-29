package petclinic

import (
	"context"

	"github.com/victorystick/givet/examples/petclinic/api"
)

type medicalRecordIn struct {
	S Staff
	P Pet
}

// medicalRecordPolicy decides access to the pet's medical record: vets
// and nurses may read it, and only a vet at the pet's own clinic may edit
// it.
func medicalRecordPolicy(_ context.Context, in medicalRecordIn) (api.MedicalRecordPolicy, error) {
	switch in.S.Role {
	case Vet:
		return api.MedicalRecordPolicy{View: true, Edit: in.S.Clinic == in.P.Clinic}, nil
	case Nurse:
		return api.MedicalRecordPolicy{View: true}, nil
	default:
		return api.MedicalRecordPolicy{}, nil
	}
}

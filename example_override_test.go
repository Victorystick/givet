package givet_test

import (
	"context"
	"fmt"
	"strings"

	"github.com/victorystick/givet"
)

type (
	OwnerID   string
	Owner     struct{ ID, Name string }
	OwnerPets []string
	NewPet    string // the request to add a pet
	PetAdded  string // the write's receipt
	PetList   string // the response after the write
)

// A request that writes and then reads what it wrote, in two runs. The
// read reuses the owner that the write loaded, and fetches the pets again,
// since the write changed them.
func ExampleOverride() {
	db := map[OwnerID][]string{"o1": {"Fido"}}
	var ownerLoads int

	reg := givet.NewRegistry()
	givet.DeclareSeed[OwnerID](reg)
	givet.DeclareSeed[NewPet](reg)
	givet.Provide(reg, func(ctx context.Context, in struct{ ID OwnerID }) (Owner, error) {
		ownerLoads++
		return Owner{ID: string(in.ID), Name: "Ada"}, nil
	})
	givet.Provide(reg, func(ctx context.Context, in struct{ O Owner }) (OwnerPets, error) {
		return append(OwnerPets{}, db[OwnerID(in.O.ID)]...), nil
	})
	givet.Provide(reg, func(ctx context.Context, in struct {
		O    Owner
		Pets OwnerPets
		New  NewPet
	}) (PetAdded, error) {
		if len(in.Pets) >= 3 {
			return "", fmt.Errorf("%s has too many pets", in.O.Name)
		}
		db[OwnerID(in.O.ID)] = append(db[OwnerID(in.O.ID)], string(in.New))
		return PetAdded(in.New), nil
	})
	givet.Provide(reg, func(ctx context.Context, in struct {
		O    Owner
		Pets OwnerPets
	}) (PetList, error) {
		return PetList(in.O.Name + ": " + strings.Join(in.Pets, ", ")), nil
	})

	ctx := context.Background()
	var owner Owner
	var added PetAdded
	if err := givet.Run(ctx, reg,
		givet.Seed(OwnerID("o1")),
		givet.Seed(NewPet("Rex")),
		givet.Into(&owner),
		givet.Into(&added),
	); err != nil {
		fmt.Println(err)
		return
	}

	// Carry over only what the write didn't change. OwnerPets isn't
	// carried, so the read fetches it again.
	var list PetList
	if err := givet.Run(ctx, reg, givet.Override(owner), givet.Into(&list)); err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println("added", added)
	fmt.Println(list)
	fmt.Println("owner loaded", ownerLoads, "time")
	// Output:
	// added Rex
	// Ada: Fido, Rex
	// owner loaded 1 time
}

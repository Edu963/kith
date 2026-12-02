// Command devusers creates the development accounts on the local Synapse.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/Edu963/kith/internal/testutil/synapseadmin"
)

func main() {
	hs := envOr("KITH_DEV_HOMESERVER", "http://localhost:8008")
	secret := envOr("KITH_DEV_SHARED_SECRET", "kith-dev-shared-secret")
	users := []struct {
		name, pw string
		admin    bool
	}{
		{"alice", "alice-dev-password", true},
		{"bob", "bob-dev-password", false},
		{"kith", "kith-dev-password", false},
	}
	for _, u := range users {
		_, err := synapseadmin.Register(context.Background(), hs, secret, u.name, u.pw, u.admin)
		switch {
		case errors.Is(err, synapseadmin.ErrUserExists):
			fmt.Printf("@%s:localhost already exists\n", u.name)
		case err != nil:
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		default:
			fmt.Printf("created @%s:localhost (password %s)\n", u.name, u.pw)
		}
	}
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

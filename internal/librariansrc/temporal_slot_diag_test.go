package librariansrc_test

import (
	"os"
)

func slotEnv(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}

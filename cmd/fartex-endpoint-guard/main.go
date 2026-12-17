// Command fartex-endpoint-guard is disabled until the enrolled management
// exchange, protected journal and exact Windows profile are qualified.
package main

import (
	"fmt"
	"os"

	// Include the platform handler in the qualification build.
	_ "github.com/oguzhanf/fartex/internal/executor/endpoint"
)

func main() {
	// Even a syntactically valid --invitation carries no write authority.
	fmt.Fprintln(os.Stderr, "endpoint containment disabled")
	os.Exit(1)
}

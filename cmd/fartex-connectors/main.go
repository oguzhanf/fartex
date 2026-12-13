// Command fartex-connectors is the service entry point for brokered collection.
package main

import (
	"fmt"
	"os"
)

func main() {
	fmt.Fprintln(os.Stderr, "Brokered collection is unavailable until the collection broker and custody services are configured.")
	os.Exit(1)
}

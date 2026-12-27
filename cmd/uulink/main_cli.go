//go:build !desktop

package main

import (
	"errors"
	"fmt"
	"os"

	"github.com/wsyzxjn/uulink/pkg/logging"
)

func main() {
	err := run(os.Args[1:], os.Stdout)
	switch {
	case err == nil:
	case errors.As(err, new(*usageError)):
		fmt.Fprintf(os.Stderr, "uulink: %v\n", err)
		os.Exit(2)
	default:
		logging.Errorf("%v", err)
		os.Exit(1)
	}
}

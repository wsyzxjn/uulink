// Command dashboard runs the API-only UI, including the browser build.
package main

import (
	"log"

	"github.com/wsyzxjn/uulink/internal/dashboard"
)

func main() {
	if err := dashboard.Run(); err != nil {
		log.Fatal(err)
	}
}

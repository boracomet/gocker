// Command older is like a Gocker from before it could replace itself, for the test of updates: it says nothing about the
// data it can read, and ends at once with the data of a newer one.
package main

import (
	"fmt"
	"log"
	"os"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "version" {
		fmt.Println("gocker v9.0.3 test/test")
		return
	}
	log.Fatal("the older version was started")
}

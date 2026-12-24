// Command broken is a version of Gocker that never comes up, for the test of updates.
package main

import (
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"

	"github.com/boracomet/gocker/internal/backup"
	"github.com/boracomet/gocker/internal/store"
	"github.com/boracomet/gocker/internal/update"
)

const version = "v9.0.2"

func main() {
	if len(os.Args) > 1 && os.Args[1] == "version" {
		fmt.Println("gocker", version, "test/test schema", store.Steps())
		return
	}
	fmt.Println("the broken version was started")
	data := os.Getenv("GOCKER_DATA")
	unlock, err := backup.Lock(data)
	if err != nil {
		log.Fatal(err)
	}
	g, err := update.Begin(data, filepath.Join(data, "gocker.db"), version, unlock)
	if err != nil {
		log.Fatal(err)
	}
	log.Fatal(g.End(nil, errors.New("broken on purpose")))
}

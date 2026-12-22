package runtime

import (
	"archive/tar"
	"fmt"
	"io"
	"os"
	"strings"
)

// fakeDockerCLI stands in for "docker build": it prints what it was given and fails when asked to.
func fakeDockerCLI() {
	fmt.Println("args", strings.Join(os.Args[1:], " "))
	for _, k := range []string{"API_URL", "DOCKER_HOST", "DOCKER_BUILDKIT", "GOCKER_SECRET", "LD_PRELOAD"} {
		fmt.Printf("env %s=%s\n", k, os.Getenv(k))
	}
	tr := tar.NewReader(os.Stdin)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			os.Exit(2)
		}
		fmt.Println("file", h.Name)
	}
	if os.Getenv("API_URL") == "fail" {
		fmt.Fprintln(os.Stderr, "ERROR: failed to solve")
		os.Exit(1)
	}
}

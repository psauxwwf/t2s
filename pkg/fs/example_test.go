package fs_test

import (
	"fmt"
	"os"
	"path/filepath"

	"t2s/pkg/fs"
)

func ExampleCopyFile() {
	dir, err := os.MkdirTemp("", "t2s-fs-example")
	if err != nil {
		fmt.Println(err)
		return
	}
	defer os.RemoveAll(dir)

	src := filepath.Join(dir, "src")
	dst := filepath.Join(dir, "dst")
	if err := os.WriteFile(src, []byte("hello"), 0o644); err != nil {
		fmt.Println(err)
		return
	}
	if err := fs.CopyFile(src, dst); err != nil {
		fmt.Println(err)
		return
	}
	data, err := os.ReadFile(dst)
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(string(data))
	// Output: hello
}

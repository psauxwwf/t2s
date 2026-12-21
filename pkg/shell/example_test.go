package shell_test

import (
	"fmt"

	"t2s/pkg/shell"
)

func ExampleCommand_String() {
	cmd := shell.New("echo", "hello")
	fmt.Println(cmd.String())
	// Output: echo hello
}

// +build ignore

package main

import (
	"fmt"

	gopapy "github.com/tamnd/gopapy/v2"
	"github.com/tamnd/gopapy/v2/parser2"
)

func main() {
	code := `import os
import pickle

def foo():
    eval("print('hi')")
    subprocess.run("ls", shell=True)
    pickle.loads(data)
    yaml.load(stream)
    cursor.execute("SELECT * FROM users WHERE id = " + user_id)
    password = "secret123"
    api_key = "abc123"
`

	mod, err := parser2.ParseString("test.py", code)
	if err != nil {
		fmt.Printf("Parse error: %v\n", err)
		return
	}

	fmt.Printf("Module: %T\n", mod)
	gopapy.Inspect(mod, func(n gopapy.Node) bool {
		fmt.Printf("Node: %T - %v\n", n, n)
		return true
	})
}
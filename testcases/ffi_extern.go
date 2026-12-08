package main

// FFI testcase: calls C functions and exports a Go function to C.
// Run with go2cpp only (go run cannot resolve the C symbols).

import "fmt"

//go:extern
func puts(s string) int

//go:extern
func strlen(s string) uintptr

//go:export
func Add(a, b int) int {
	return a + b
}

func main() {
	puts("hello from C")
	n := strlen("four")
	fmt.Println(n)
	fmt.Println(Add(2, 3))
}

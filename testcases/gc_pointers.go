package main

// GC and escape testcase: a long-lived linked list plus an address-taken
// local that must live on the GC heap.

import "fmt"

type Node struct {
	V    int
	Next *Node
}

// makeCounter returns a pointer to a local: the local must escape to the heap.
func makeCounter() *int {
	x := 0
	return &x
}

func main() {
	head := &Node{}
	for i := 0; i < 100000; i++ {
		head = &Node{V: i, Next: head}
	}
	sum := 0
	for n := head; n != nil; n = n.Next {
		sum += n.V
	}
	fmt.Println(sum)

	p := makeCounter()
	*p = 7
	fmt.Println(*p)
}

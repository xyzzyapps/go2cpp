package main

// Raylib FFI testcase: calls functions from the raylib C library through
// extern "C" declarations. Only functions that work without a window are
// used, so the test is headless.
//
//go:link -lraylib

import "fmt"

// Color mirrors raylib's Color struct (unsigned char r, g, b, a).
type Color struct {
	R uint8
	G uint8
	B uint8
	A uint8
}

//go:extern
func ColorToInt(color Color) int

//go:extern
func GetPixelDataSize(width int, height int, format int) int

//go:extern
func TextToInteger(text string) int

//go:extern
func TextToFloat(text string) float32

//go:extern
func SetRandomSeed(seed uint)

//go:extern
func GetRandomValue(min int, max int) int

func main() {
	fmt.Println(ColorToInt(Color{0, 255, 0, 255}))
	fmt.Println(GetPixelDataSize(2, 2, 7)) // 2x2 pixels, RGBA8888
	fmt.Println(TextToInteger("1234"))
	fmt.Println(TextToFloat("3.5"))
	SetRandomSeed(42)
	v := GetRandomValue(1, 6)
	if v >= 1 && v <= 6 {
		fmt.Println("random in range")
	} else {
		fmt.Println("random out of range:", v)
	}
}

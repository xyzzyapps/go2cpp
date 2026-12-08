package main

// Raylib GUI testcase: a rotating wireframe cube in a real window.
//
// The window runs for a fixed number of frames so the automated test
// terminates; run the binary directly (or raise maxFrames) to watch it.
// The test is skipped when no window can be created (headless session).
//
//go:link -lraylib

import "fmt"

// Vector3 mirrors raylib's Vector3 (float x, y, z).
type Vector3 struct {
	X float32
	Y float32
	Z float32
}

// Color mirrors raylib's Color (unsigned char r, g, b, a).
type Color struct {
	R uint8
	G uint8
	B uint8
	A uint8
}

// Camera3D mirrors raylib's Camera3D struct layout.
type Camera3D struct {
	Position   Vector3
	Target     Vector3
	Up         Vector3
	Fovy       float32
	Projection int
}

//go:extern
func SetTraceLogLevel(level int)

//go:extern
func InitWindow(width int, height int, title string)

//go:extern
func IsWindowReady() bool

//go:extern
func WindowShouldClose() bool

//go:extern
func SetTargetFPS(fps int)

//go:extern
func BeginDrawing()

//go:extern
func EndDrawing()

//go:extern
func ClearBackground(color Color)

//go:extern
func BeginMode3D(camera Camera3D)

//go:extern
func EndMode3D()

//go:extern
func rlPushMatrix()

//go:extern
func rlPopMatrix()

//go:extern
func rlRotatef(angle float32, x float32, y float32, z float32)

//go:extern
func DrawCubeWires(position Vector3, width float32, height float32, length float32, color Color)

//go:extern
func CloseWindow()

const maxFrames = 120

func main() {
	// LOG_NONE = 7: keep raylib's own logging out of the program output
	SetTraceLogLevel(7)
	InitWindow(480, 360, "go2cpp rotating cube")
	if !IsWindowReady() {
		fmt.Println("no window")
		return
	}
	SetTargetFPS(60)

	camera := Camera3D{
		Position:   Vector3{5, 5, 5},
		Target:     Vector3{0, 0, 0},
		Up:         Vector3{0, 1, 0},
		Fovy:       45,
		Projection: 0, // CAMERA_PERSPECTIVE
	}

	frames := 0
	for frames < maxFrames && !WindowShouldClose() {
		angle := float32(frames) * 3
		BeginDrawing()
		ClearBackground(Color{20, 20, 30, 255})
		BeginMode3D(camera)
		rlPushMatrix()
		rlRotatef(angle, 1, 1, 0)
		DrawCubeWires(Vector3{0, 0, 0}, 2, 2, 2, Color{255, 200, 0, 255})
		rlPopMatrix()
		EndMode3D()
		EndDrawing()
		frames++
	}
	CloseWindow()
	fmt.Println("rendered frames:", frames)
}

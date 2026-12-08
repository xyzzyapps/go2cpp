package main

// End-to-end tests: for every testcase, the program is run with "go run"
// and also compiled with go2cpp + the C++ compiler; both outputs must match
// (order-insensitively for map iteration).

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

const testcaseDirectory = "testcases"

var testPrograms = []string{
	"multiline_string",
	"cpp_call",
	"interfaces",
	"if_switch_init",
	"stdlib_misc",
	"copy_vec",
	"struct_tag",
	"var_string",
	"var_multi",
	"string_args",
	"importpkg/main",
	"defer",
	"iota",
	"map_struct",
	"for_range_map_key_value",
	"for_range_map_value",
	"for_range_map_key",
	"has_suffix",
	"index",
	"join",
	"replace",
	"split",
	"splitn",
	"sprintf_mixed",
	"printf_v",
	"iota_expr",
	"slice_str",
	"slice_vec",
	"append",
	"string_map",
	"struct",
	"var2",
	"for_range_both",
	"for_endless",
	"for_range_single",
	"for_range_list",
	"for_regular",
	"trimspace",
	"printf",
	"multiple",
	"prefix",
	"contains",
	"if",
	"var",
	"output_char2",
	"var_zero",
	"output_char",
	"const",
	"continue",
	"types",
	"if_minus_one",
	"goto",
	"switch",
	"hello",
	"sprintf",
	"multiline_map",
	"gc_pointers",
	"ffi_extern",
	"raylib_ffi",
	"raylib_cube",
}

// Programs that cannot run with "go run" (they need C symbols). Their
// expected stdout is stored in testcases/<name>.expected.
var noGoRun = map[string]bool{
	"ffi_extern":  true,
	"raylib_ffi":  true,
	"raylib_cube": true,
}

// Programs with unordered words as the output (map iteration order).
var unorderedOutput = []string{
	"string_map",
	"for_range_map_key_value",
	"for_range_map_value",
	"for_range_map_key",
}

// go2cppBinary returns the path to the go2cpp executable built by "go build".
func go2cppBinary() string {
	if runtime.GOOS == "windows" {
		return ".\\go2cpp.exe"
	}
	return "./go2cpp"
}

// testcaseBinary returns the path of the compiled testcase executable.
func testcaseBinary(program string) string {
	name := filepath.Join(testcaseDirectory, program)
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	return name
}

func assertEqual(t *testing.T, a interface{}, b interface{}, message string) {
	if a == b {
		return
	}
	if len(message) == 0 {
		message = fmt.Sprintf("%v != %v", a, b)
	}
	t.Fatal(message)
}

// Run executes a command and returns stdout and stderr.
func Run(cmdString string) (string, string, error) {
	var outputStdout, outputStderr bytes.Buffer
	fields := strings.Fields(cmdString)
	cmd := exec.Command(fields[0], fields[1:]...)
	cmd.Stdout = &outputStdout
	cmd.Stderr = &outputStderr
	err := cmd.Run()
	return outputStdout.String(), outputStderr.String(), err
}

// RunWithDLLPath runs a command with the CXX directory prepended to PATH,
// since MinGW-built binaries need the compiler runtime DLLs.
func RunWithDLLPath(cmdString string) (string, string, error) {
	var outputStdout, outputStderr bytes.Buffer
	fields := strings.Fields(cmdString)
	cmd := exec.Command(fields[0], fields[1:]...)
	if cxx := os.Getenv("CXX"); cxx != "" {
		cmd.Env = append(os.Environ(), "PATH="+filepath.Dir(cxx)+string(os.PathListSeparator)+os.Getenv("PATH"))
	}
	cmd.Stdout = &outputStdout
	cmd.Stderr = &outputStderr
	err := cmd.Run()
	return outputStdout.String(), outputStderr.String(), err
}

func exists(filename string) bool {
	_, err := os.Stat(filename)
	return err == nil
}

// normalize converts CRLF line endings to LF (MinGW text mode vs Go).
func normalize(s string) string {
	return strings.ReplaceAll(s, "\r\n", "\n")
}

func TestPrograms(t *testing.T) {
	if _, _, err := Run("go build"); err != nil {
		t.Fatal(err)
	}
	go2cpp := go2cppBinary()
	for _, program := range testPrograms {
		gofile := filepath.Join(testcaseDirectory, program+".go")
		binary := testcaseBinary(program)

		if !exists(gofile) {
			t.Fatal(gofile + " does not exist!")
		}

		if noGoRun[program] {
			expected, err := os.ReadFile(filepath.Join(testcaseDirectory, program+".expected"))
			if err != nil {
				t.Fatal(err)
			}
			fmt.Println("[ c++] Compiling and running " + gofile + " (using go2cpp, no go run)...")
			if _, stderr, err := Run(go2cpp + " " + gofile + " -o " + binary); err != nil {
				if strings.Contains(stderr, "cannot find -lraylib") {
					t.Skip("raylib is not installed")
				}
				t.Fatal("transpilation failed: " + stderr)
			}
			stdout, stderr, err := RunWithDLLPath(binary)
			os.Remove(binary)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(stdout, "no window") {
				t.Skip(program + " needs a GUI session")
			}
			assertEqual(t, normalize(string(expected)), normalize(stdout), "unexpected stdout for "+program)
			assertEqual(t, "", normalize(stderr), "unexpected stderr for "+program)
			continue
		}

		fmt.Println("[go  ] Compiling and running " + gofile + " (using go run)...")
		stdoutGo, stderrGo, err := Run("go run " + gofile)
		if err != nil {
			t.Fatal(err)
		}

		fmt.Println("[ c++] Compiling and running " + gofile + " (using go2cpp)...")
		stdoutTgc, stderrTgc, runErr := func() (string, string, error) {
			if _, _, err := Run(go2cpp + " " + gofile + " -o " + binary); err != nil {
				return "", "", err
			}
			return RunWithDLLPath(binary)
		}()
		if runErr != nil {
			// Transpilation or execution failed; print the transpiler output
			// for diagnosis, retry once for Windows AV file locks.
			stdoutT, stderrT, transpileErr := Run(go2cpp + " " + gofile + " -O")
			if transpileErr != nil {
				fmt.Println("TRANSPILATION FAILED:", gofile)
				fmt.Println(stdoutT, stderrT)
				t.Fatal(transpileErr)
			}
			time.Sleep(200 * time.Millisecond)
			stdoutTgc, stderrTgc, runErr = RunWithDLLPath(binary)
			if runErr != nil {
				fmt.Fprintln(os.Stderr, gofile)
				t.Fatal("running the compiled binary failed: " + runErr.Error())
			}
		}
		os.Remove(binary)

		if slices.Contains(unorderedOutput, program) {
			words1 := strings.Split(strings.TrimSpace(stdoutGo), " ")
			words2 := strings.Split(strings.TrimSpace(stdoutTgc), " ")
			for _, word := range words1 {
				if !slices.Contains(words2, word) {
					fmt.Println(words2, "DOES NOT HAVE", word)
					assertEqual(t, stdoutGo, stdoutTgc, "go2cpp and go run should produce the same list of words on stdout")
				}
			}
			for _, word := range words2 {
				if !slices.Contains(words1, word) {
					fmt.Println(words1, "DOES NOT HAVE", word)
					assertEqual(t, stdoutGo, stdoutTgc, "go2cpp and go run should produce the same list of words on stdout")
				}
			}
			continue
		}

		assertEqual(t, normalize(stdoutGo), normalize(stdoutTgc), "go2cpp and go run should produce the same output on stdout")
		assertEqual(t, normalize(stderrGo), normalize(stderrTgc), "go2cpp and go run should produce the same output on stderr")
	}
}

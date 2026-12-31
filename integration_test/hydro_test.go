//go:build integration && linux

package integration_test

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Commands from hydro-dev/Hydro packages/hydrooj/setting.yaml (9a094516).
// Keep the original jar command: moving from /tmp to /w exercises EXDEV.
// Run only the exported artifact, so leftover source or classes cannot hide failures.
func TestSeccomp_Hydro(t *testing.T) {
	// CI may supply a read-only toolchain outside /usr/bin.
	tool := func(name string) string {
		if path := os.Getenv("HYDRO_" + strings.ToUpper(name)); path != "" {
			return path
		}
		for _, dir := range []string{"/usr/bin", "/usr/local/bin", "/usr/local/.ghcup/bin"} {
			path := filepath.Join(dir, name)
			if _, err := os.Stat(path); err == nil {
				return path
			}
		}
		return "/usr/bin/" + name
	}
	java, pypy := tool("java"), tool("pypy3")
	javaBin := filepath.Dir(java)
	const pythonSource = `import shutil
with open('/tmp/src', 'w') as f:
    f.write('42')
shutil.copyfile('/tmp/src', 'dest')
print(open('dest').read())`
	type language struct {
		name, sourceFile, source, target string
		compile, run                     []string
	}
	native := []string{"/w/foo"}
	languages := []language{
		{"bash", "foo.sh", `set -e
echo 42 >/tmp/src
cp /tmp/src dest
cat dest`, "", nil, []string{"/bin/bash", "foo.sh"}},
		{"c", "foo.c", "#include <stdio.h>\nint main(void){puts(\"42\");}", "foo", strings.Fields("/usr/bin/gcc -Wall --std=c99 -o foo foo.c -lm"), native},
		{"java", "Main.java", "public class Main {public static void main(String[] args){System.out.println(42);}}", "Main.jar", []string{"/usr/bin/bash", "-c", "javac -d /w -encoding utf8 ./Main.java && jar cvf Main.jar *.class >/dev/null"}, []string{java, "-cp", "Main.jar", "Main"}},
		{"kt.jvm", "foo.kt", `fun main() = println(42)`, "foo.jar", strings.Fields(tool("kotlinc") + " -include-runtime -d foo.jar foo.kt"), []string{java, "-jar", "foo.jar"}},
		{"py.pypy3", "foo.py", pythonSource, "foo", []string{"/bin/bash", "-c", `"$1" -c "import py_compile; py_compile.compile('/w/foo.py', '/w/foo', doraise=True)" && mv foo.py foo`, "bash", pypy}, []string{"/bin/bash", "-c", `mv foo foo.py && "$1" -B foo.py`, "bash", pypy}},
		{"php", "foo.php", `<?php
file_put_contents("/tmp/src", "42");
if (!copy("/tmp/src", "dest")) exit(1);
readfile("dest");`, "", nil, strings.Fields(tool("php") + " foo.php")},
		{"rs", "foo.rs", `use std::fs;
fn main() {
    fs::write("/tmp/src", "42").unwrap();
    fs::copy("/tmp/src", "dest").unwrap();
    print!("{}", fs::read_to_string("dest").unwrap());
}`, "foo", strings.Fields(tool("rustc") + " -O -o /w/foo /w/foo.rs"), native},
		{"hs", "foo.hs", "main = print 42", "foo", strings.Fields(tool("ghc") + " -O -outputdir /tmp -o foo foo.hs"), native},
		{"js", "foo.js", `const fs = require("fs");
fs.writeFileSync("/tmp/src", "42");
fs.copyFileSync("/tmp/src", "dest");
console.log(fs.readFileSync("dest", "utf8"));`, "", nil, strings.Fields(tool("node") + " /w/foo.js")},
		{"go", "foo.go", `package main

import (
    "io"
    "net"
    "os"
)

func check(err error) { if err != nil { panic(err) } }

func main() {
    listener, err := net.Listen("unix", "/tmp/sock")
    check(err)
    src, err := net.Dial("unix", "/tmp/sock")
    check(err)
    conn, err := listener.Accept()
    check(err)
    _, err = src.Write([]byte("42"))
    check(err)
    check(src.Close())
    dst, err := os.Create("dest")
    check(err)
    _, err = io.Copy(dst, conn)
    check(err)
    check(dst.Close())
    data, err := os.ReadFile("dest")
    check(err)
    os.Stdout.Write(data)
}`, "foo", []string{tool("go"), "build", "-o", "foo", "foo.go"}, native},
		{"rb", "foo.rb", `File.write("/tmp/src", "42")
IO.copy_stream("/tmp/src", "dest")
puts File.read("dest")`, "", nil, strings.Fields(tool("ruby") + " foo.rb")},
	}
	for _, py := range []string{"python", "python3"} {
		exe := tool(py)
		languages = append(languages, language{py, "foo.py", pythonSource, "foo", []string{exe, "-c", `import py_compile; py_compile.compile('/w/foo.py', '/w/foo', doraise=True)`}, []string{exe, "foo"}})
	}
	// cc and cc.cc14 use the same command.
	for _, std := range []string{"98", "11", "14", "17", "20"} {
		for _, opt := range []string{"", " -O2"} {
			compile := fmt.Sprintf("/usr/bin/g++ -Wall -std=c++%s -o foo foo.cc -lm%s -I/include", std, opt)
			source := "#include <iostream>\nint main(){std::cout << 42;}"
			if std == "17" || std == "20" {
				source = `#include <filesystem>
#include <fstream>
#include <iostream>
int main(){
    std::ofstream("/tmp/src") << "42";
    std::filesystem::copy_file("/tmp/src", "dest");
    std::cout << std::ifstream("dest").rdbuf();
}`
			}
			languages = append(languages, language{"cc" + std + strings.TrimSpace(opt), "foo.cc", source, "foo", strings.Fields(compile), native})
		}
	}
	// Distinct VJ4 commands from packages/hydrojudge/langs.yaml.
	// Other supported entries are identical to the HydroOJ commands.
	for _, l := range languages {
		switch l.name {
		case "c":
			l.compile = strings.Fields("/usr/bin/gcc -O2 -Wall -std=c99 -o foo foo.c -lm")
		case "cc11-O2":
			l.compile = strings.Fields("/usr/bin/g++ -O2 -Wall -std=c++11 -o foo foo.cc -lm")
		case "java":
			l.run = []string{java, "-Dfile.encoding=UTF-8", "-cp", "Main.jar", "Main"}
		case "go":
			l.compile = []string{tool("go"), "build", "-o", "/w/foo", "/w/foo.go"}
		case "hs":
			l.compile = []string{tool("ghc"), "-O", "-outputdir", "/tmp", "-o", "/w/foo", "/w/foo.hs"}
		default:
			continue
		}
		l.name = "vj4-" + l.name
		languages = append(languages, l)
	}
	client := &http.Client{Timeout: 90 * time.Second}
	for _, l := range languages {
		t.Run(l.name, func(t *testing.T) {
			tools := []string{l.run[0]}
			if l.compile != nil {
				tools = []string{l.compile[0]}
			}
			switch l.name {
			case "java", "vj4-java":
				tools = append(tools, java, javaBin+"/javac", javaBin+"/jar")
			case "py.pypy3":
				tools = append(tools, pypy)
			case "kt.jvm":
				tools = append(tools, java)
			}
			for _, path := range tools {
				if _, err := os.Stat(path); os.IsNotExist(err) {
					t.Skipf("missing %s", path)
				} else if err != nil {
					t.Fatal(err)
				}
			}
			execute := func(args []string, file string, input CmdFile, outputs ...string) Result {
				t.Helper()
				cmd := Cmd{Args: args, Env: []string{"PATH=" + javaBin + ":/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin", "HOME=/w"},
					Files:    []*CmdFile{{Src: "/dev/null"}, {Name: "stdout", Max: 16384}, {Name: "stderr", Max: 16384}},
					CPULimit: 60e9, MemoryLimit: 1024 << 20, ProcLimit: 128,
					CopyIn: map[string]CmdFile{file: input}, CopyOutCached: outputs}
				r := postSeccompRequest(t, client, Request{Cmd: []Cmd{cmd}})[0]
				if r.Status != "Accepted" {
					t.Fatalf("%q: %s (%d) %s stdout=%q stderr=%q", args, r.Status, r.ExitStatus, r.Error, r.Files["stdout"], r.Files["stderr"])
				}
				return r
			}
			file, input := l.sourceFile, CmdFile{Content: l.source}
			if l.compile != nil {
				r := execute(l.compile, file, input, l.target)
				id := r.FileIDs[l.target]
				if id == "" {
					t.Fatalf("missing %s: %+v", l.target, r)
				}
				defer func() {
					req, _ := http.NewRequest(http.MethodDelete, fileURL+id, nil)
					resp, err := client.Do(req)
					if err != nil {
						t.Error(err)
						return
					}
					resp.Body.Close()
				}()
				file, input = l.target, CmdFile{FileID: id}
			}
			r := execute(l.run, file, input)
			if strings.TrimSpace(r.Files["stdout"]) != "42" {
				t.Fatalf("unexpected output: %v", r.Files)
			}
		})
	}
}

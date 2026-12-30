// Testpart runs a part of all Go tests, with the race detector and in several processes at the same
// time. The pipeline divides the tests among machines with it, see .github/workflows/ci.yml. For work
// on the code, "go test ./..." is simpler and does the same.
//
//	go run ./scripts/testpart -part 1 -of 2
//
// Nobody has to say to which part a test belongs: the test programs are asked for their tests, like
// "go test -list" does, and these are dealt out like cards. Every test that this part should run
// must also have said that it has run. A skipped test or subtest is a failure here, or nobody
// would notice that it is missing. With -record, the names of all tests and of those that have
// run are put into a directory, so that the sum of all parts can be checked too.
package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

// A testPackage is a Go package with tests.
type testPackage struct {
	path    string // for people, like github.com/davidsarkany/dfs/internal/server
	dir     string // where its tests expect to run
	program string
}

type test struct {
	in   *testPackage
	name string
}

func (t test) String() string { return t.in.path + " " + t.name }

func main() {
	log.SetFlags(0)
	part := flag.Int("part", 1, "which part to run, from 1")
	of := flag.Int("of", 1, "how many parts there are")
	processes := flag.Int("processes", 2, "how many processes run this part at the same time")
	record := flag.String("record", "", "a directory for the names of all tests and of those that have run")
	flag.Parse()
	if flag.NArg() > 0 || *of < 1 || *part < 1 || *part > *of || *processes < 1 {
		flag.Usage()
		os.Exit(2)
	}
	if err := run(*part, *of, *processes, *record); err != nil {
		log.Fatalln("FAILED:", err)
	}
}

func run(part, of, processes int, record string) error {
	programs, err := os.MkdirTemp("", "testpart-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(programs)
	all, err := listTests(programs)
	if err != nil {
		return err
	}

	// The tests of one file often need similar time, and they are beside each other in the list.
	hands := make([][]test, processes)
	count := 0
	for i, t := range all {
		if i%of == part-1 {
			hands[i/of%processes] = append(hands[i/of%processes], t)
			count++
		}
	}
	fmt.Printf("Part %d of %d: %d of %d tests, in %d processes.\n", part, of, count, len(all), processes)

	results := make([]result, processes)
	var wait sync.WaitGroup
	for i, hand := range hands {
		wait.Go(func() { results[i] = runTests(hand) })
	}
	wait.Wait()

	var ran []test
	var failures []error
	for i, r := range results {
		fmt.Printf("Process %d: %d tests in %s.\n", i+1, len(r.ran), r.took.Round(time.Second))
		ran = append(ran, r.ran...)
		failures = append(failures, r.failures...)
	}
	if record != "" {
		failures = append(failures,
			writeNames(filepath.Join(record, fmt.Sprintf("%d.all", part)), all),
			writeNames(filepath.Join(record, fmt.Sprintf("%d.ran", part)), ran))
	}
	return errors.Join(failures...)
}

// listTests builds the test programs of all packages and asks them for their tests.
func listTests(programs string) ([]test, error) {
	list, err := output(exec.Command("go", "list", "-f", "{{if or .TestGoFiles .XTestGoFiles}}{{.ImportPath}}\t{{.Dir}}{{end}}", "./..."))
	if err != nil {
		return nil, err
	}
	var all []test
	for i, line := range strings.Split(strings.TrimSpace(list), "\n") {
		path, dir, _ := strings.Cut(line, "\t")
		p := &testPackage{path, dir, filepath.Join(programs, fmt.Sprintf("%d.test", i))}
		if _, err := output(exec.Command("go", "test", "-race", "-c", "-o", p.program, p.path)); err != nil {
			return nil, err
		}
		ask := exec.Command(p.program, "-test.list", ".")
		ask.Dir = dir
		names, err := output(ask)
		if err != nil {
			return nil, err
		}
		for _, name := range strings.Fields(names) {
			if !strings.HasPrefix(name, "Benchmark") { // go test runs these only if it is told to
				all = append(all, test{p, name})
			}
		}
	}
	if len(all) == 0 {
		return nil, errors.New("there are no tests")
	}
	return all, nil
}

func output(cmd *exec.Cmd) (string, error) {
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("%s: %w\n%s", cmd, err, out)
	}
	return string(out), nil
}

// A result is how the tests of one process have ended.
type result struct {
	ran      []test // whether they have succeeded or not
	failures []error
	took     time.Duration
}

// runTests runs tests one package after another.
func runTests(tests []test) result {
	began := time.Now()
	var r result
	for len(tests) > 0 {
		p := tests[0].in
		end := slices.IndexFunc(tests, func(t test) bool { return t.in != p })
		if end < 0 {
			end = len(tests)
		}
		r.runPackage(p, tests[:end])
		tests = tests[end:]
	}
	r.took = time.Since(began)
	return r
}

// An event is what test2json says, see "go doc test2json".
type event struct {
	Action string
	Test   string
	Output string
}

func (r *result) runPackage(p *testPackage, tests []test) {
	names := make([]string, len(tests))
	for i, t := range tests {
		names[i] = regexp.QuoteMeta(t.name)
	}
	// The same options as "go test" uses.
	cmd := exec.Command("go", "tool", "test2json", "-p", p.path, p.program, "-test.v=test2json",
		"-test.paniconexit0", "-test.timeout=15m", "-test.run=^("+strings.Join(names, "|")+")$")
	cmd.Dir = p.dir
	events, err := cmd.StdoutPipe()
	if err != nil {
		r.fail(p, "", err)
		return
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		r.fail(p, "", err)
		return
	}

	// Only what a test that has failed has written is worth reading. Tests can run at the same time,
	// so it is kept until they end. What belongs to no test has an empty name.
	written := map[string]*strings.Builder{"": {}}
	ended := map[string]int{}
	skipped := map[string]bool{} // also if only a subtest was
	hasFailed := false
	lines := json.NewDecoder(bufio.NewReader(events))
	for {
		var e event
		if err := lines.Decode(&e); err == io.EOF {
			break
		} else if err != nil {
			r.fail(p, "", fmt.Errorf("test2json: %w", err))
			io.Copy(io.Discard, events)
			break
		}
		name, _, isPartOfTest := strings.Cut(e.Test, "/")
		switch {
		case e.Action == "output":
			if written[name] == nil {
				written[name] = &strings.Builder{}
			}
			if !strings.HasPrefix(e.Output, "=== ") {
				written[name].WriteString(e.Output)
			}
		case e.Action == "skip":
			skipped[name] = true
			r.failures = append(r.failures, fmt.Errorf("%s %s was skipped", p.path, e.Test))
			if !isPartOfTest {
				ended[name]++
				show(p, written[name].String())
				delete(written, name)
			}
		case name == "" || isPartOfTest:
		case e.Action == "pass" || e.Action == "fail":
			ended[name]++
			text := written[name].String()
			delete(written, name)
			if e.Action == "fail" {
				hasFailed = true
				r.fail(p, text, fmt.Errorf("%s %s", p.path, name))
			} else if skipped[name] || strings.Contains(text, "DATA RACE") {
				// A race is said once, maybe while another test than the one that fails was speaking.
				show(p, text)
			}
		}
	}

	// It has ended without a result for these: after a panic, or because it took too long.
	unfinished := slices.Sorted(maps.Keys(written))
	if err := cmd.Wait(); err != nil {
		for _, name := range unfinished {
			show(p, written[name].String())
		}
		if !hasFailed || len(unfinished) > 1 {
			r.failures = append(r.failures, fmt.Errorf("%s: %w", p.path, err))
		}
	}
	for _, t := range tests {
		if n := ended[t.name]; n != 1 {
			r.failures = append(r.failures, fmt.Errorf("%s has ended %d times instead of once", t, n))
		}
		for range ended[t.name] {
			if !skipped[t.name] {
				r.ran = append(r.ran, t)
			}
		}
		delete(ended, t.name)
	}
	for name := range ended {
		r.failures = append(r.failures, fmt.Errorf("%s %s has run, but is not in this part", p.path, name))
	}
}

func (r *result) fail(p *testPackage, text string, err error) {
	show(p, text)
	r.failures = append(r.failures, err)
}

// show writes a text in one piece: several processes do that.
func show(p *testPackage, text string) {
	if text != "" {
		fmt.Print("\n" + p.path + ":\n" + text)
	}
}

// writeNames makes a file with a line for each test.
func writeNames(path string, tests []test) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	var text strings.Builder
	for _, t := range tests {
		fmt.Fprintln(&text, t)
	}
	return os.WriteFile(path, []byte(text.String()), 0o644)
}

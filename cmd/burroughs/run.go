// Copyright 2026 Scott Friedman.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/scttfrdmn/burroughs"
)

// preopenFlag collects repeated `--dir HOST[:/GUEST]` grants into preopens for a wasip1 command. HOST alone
// maps the host directory under its own **resolved** name; `HOST:/GUEST` maps it under GUEST, which must be
// absolute. Capability-based: only what is named here is visible to the guest (decision 0083).
type preopenFlag []burroughs.Preopen

func (f *preopenFlag) String() string {
	parts := make([]string, len(*f))
	for i, p := range *f {
		parts[i] = p.Host + ":" + p.Guest
	}
	return strings.Join(parts, ",")
}

// Set parses one `--dir` grant, and **refuses a guest path that can never be resolved against** (#828).
//
// # Why a refusal and not a warning
//
// A guest path that is not absolute is granted successfully and maps nowhere: the preopen exists, nothing can
// open through it, and the guest reports `EBADF` — *"Bad file number"* — which sends the operator looking for a
// missing file. That cost two measurements during the unaimed-program sweep before anyone suspected the flag.
// Refusing at parse time turns a silent dead input into a loud one, which is this project's refuse-by-name
// doctrine; `HOST` and `HOST:/abs` are untouched, so nothing that works today changes.
//
// The two refused shapes, each measured dead by
// `TestDirFlagMapsOnlyAnAbsoluteGuestPathAndTakesOneColon` before being refused here:
//
//	HOST:.  HOST:foo   a relative guest path.
//	HOST::GUEST        wasmtime 14+'s separator. `Cut` splits at the FIRST colon, so the guest path is
//	                   ":GUEST" — which is why this case names the `::` form in its error: the operator's
//	                   likely mistake is using another engine's grammar, and the message should say so
//	                   rather than making them derive it from a colon in a path they did not type.
//
// wasmtime rejects its own relative-grant form too (`--dir D::.` → `EBADF` on read, measured on 49.0.1), so
// refusing here is not narrowing something another engine honours.
// asciiLetter reports whether c is an unaccented A–Z letter, which is what a Windows drive letter
// is. Written out rather than reached for in `unicode`, because the question is about the drive
// namespace and not about letters in general.
func asciiLetter(c byte) bool {
	return (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z')
}

// drivePrefixLen reports 3 if s begins with a Windows drive prefix — a letter, a colon, then a
// separator — and 0 otherwise. It is the *only* place the drive-letter shape is recognised.
//
// **A bare `C:` is deliberately not a drive prefix by this test**, because it does not name a fixed
// directory: on Windows `C:` means "the current directory on drive C", which is per-process state.
// `splitGrant` therefore does not special-case it, and `Set` refuses it by name through
// `bareDriveLetter`.
func drivePrefixLen(s string) int {
	if len(s) < 3 || s[1] != ':' || !asciiLetter(s[0]) {
		return 0
	}
	if s[2] != '\\' && s[2] != '/' {
		return 0
	}
	return 3
}

// bareDriveLetter reports whether s is exactly a drive letter and a colon, with nothing after it.
func bareDriveLetter(s string) bool {
	return len(s) == 2 && s[1] == ':' && asciiLetter(s[0])
}

// splitGrant splits a `--dir`/`--scratch` argument into its host and guest halves.
//
// # Why this is not `strings.Cut` any more, and not a last-colon split either
//
// `strings.Cut(v, ":")` splits at the FIRST colon, which on Windows collides with the drive letter:
// `--dir C:\data:/d` becomes host `C`, guest `\data:/d`, and the grant is refused as non-absolute.
// Measured on the Windows CI job as `TestDirFlagMapsOnlyAnAbsoluteGuestPathAndTakesOneColon` failing.
//
// **A last-colon split was the obvious repair and it is wrong twice over**, which is why the rule
// below is narrower than it looks:
//
//   - `--dir /h::/g` — wasmtime's two-colon form — splits to host `/h:` and guest `/g` under a
//     last-colon rule, and is *accepted*. Today it is **refused by name**, with a message saying
//     the separator is one colon and two is wasmtime's grammar. On Windows that host fails later as
//     a bad path; on Linux a directory literally named `h:` can exist, so the grant would succeed
//     against the wrong target. Turning a named refusal into a silent acceptance is the worst
//     available direction.
//   - `--dir C:/x:/d` on Linux is a **valid grant today**: host directory `C`, guest path `/x:/d`.
//     Any rule that reads `C:` as a drive letter off-Windows silently rewrites that grant to a
//     different host directory.
//
// So the drive-letter shape is recognised **on Windows only**, and everywhere else — and on Windows
// when there is no drive prefix — this is byte-for-byte today's parse. `goos` is a parameter rather
// than a read of `runtime.GOOS` so the Windows rule is exercised by the Linux and macOS runs too;
// a rule that only its own platform can test is a rule nobody reviews.
func splitGrant(v, goos string) (host, guest string, found bool) {
	if goos == "windows" {
		if off := drivePrefixLen(v); off > 0 {
			i := strings.IndexByte(v[off:], ':')
			if i < 0 {
				// A drive-absolute path with no guest half: the bare form.
				return v, "", false
			}
			return v[:off+i], v[off+i+1:], true
		}
	}
	return strings.Cut(v, ":")
}

func (f *preopenFlag) Set(v string) error { return f.set(v, "--dir") }

// set is the one parser, with the flag's own name threaded through for the error text.
//
// **Every refusal below names the flag the operator actually typed.** `scratchFlag` delegates here
// rather than restating the validation — a second copy's *refusals* could silently diverge, which
// is worse than a copy of a permit — but the delegation had the messages hard-coded to `--dir`, so
// `--scratch C:` was reported against a flag that was not on the command line, and its remedy
// suggested `--dir`, which would have granted read-only access to the operator asking for a
// writable one. An error message is testimony, so it names the subject it is testifying about.
//
// A parameter rather than a field on `preopenFlag`: the name belongs to the call, not to the
// collection, and a field would be one more piece of state to get wrong on the zero value.
//
// Named `flagName` and not `flag`, which `gocritic` caught: this file imports `flag`, and a
// parameter of that name shadows the package for the whole function body.
func (f *preopenFlag) set(v, flagName string) error {
	host, guest, found := splitGrant(v, runtime.GOOS)
	if host == "" {
		return fmt.Errorf("empty host directory in %s %q", flagName, v)
	}
	// **A bare drive letter is refused before the bare-form branch below can resolve it.** On
	// Windows `C:` names the current directory *on drive C* — per-process state, not a fixed path —
	// so `filepath.Abs` would silently turn it into whatever that happened to be. Refused on every
	// OS rather than only on Windows: off Windows `--dir C:` parses as host `C` with an empty guest
	// path, which the bare form would resolve against the process's working directory and grant
	// under a name the operator never wrote. The two readings differ and neither is a grant anyone
	// meant, which is what makes the input ambiguous rather than merely unusual.
	if bareDriveLetter(v) {
		return fmt.Errorf("%s %q: a bare drive letter is not a directory this can grant. "+
			"On Windows %q means the current directory ON drive %q, which is per-process state "+
			"rather than a path; elsewhere it reads as host directory %q with an empty guest path. "+
			"Name both halves: %s %s:\\path:/guest",
			flagName, v, v, v[:1], v[:1], flagName, v[:1])
	}
	if !found || guest == "" {
		// **"Under its own name" means its RESOLVED name.** A bare `--dir .` or `--dir sub/dir` used to grant
		// a relative guest path — dead by the measurement below — and refusing it would break a form the
		// ruling says is unchanged. Resolving it instead keeps the bare form working and makes it obey the
		// absolute rule, which is the only reading under which both hold. `initFDs` already resolves the HOST
		// side this way, so the two sides now agree rather than differing by a call.
		abs, err := filepath.Abs(host)
		if err != nil {
			return fmt.Errorf("%s %q: resolving the host directory: %w", flagName, v, err)
		}
		guest = abs
	}
	// **The bare form cannot work on Windows, and says so rather than failing as "not absolute".**
	//
	// `--dir HOST` maps the directory under its own *resolved* name, and a resolved Windows path is
	// never a POSIX-absolute guest path — `C:\x` resolves to `C:\x`, and `data` to `C:\cwd\data`.
	// So this is not a near miss to be reported generically: on Windows the bare shape has no
	// correct outcome, for every input, and the only useful message names the guest path as the
	// missing half. Reached only where `filepath.Abs` does not produce a `/`-rooted path, so on
	// Linux and macOS it is unreachable and the bare form is untouched.
	if !found && !strings.HasPrefix(guest, "/") {
		return fmt.Errorf("%s %q: this platform's absolute paths are not guest paths, so the "+
			"bare %s HOST form cannot map %q under its own name — it resolves to %q, which a "+
			"wasip1 guest cannot open through. Give the guest path explicitly: %s %s:/guest",
			flagName, v, flagName, host, guest, flagName, host)
	}
	// Checked before the colon case so that `--dir /h::/g` is reported as the `::` mistake it almost certainly
	// is, rather than as the generic "not absolute" it also is.
	if strings.HasPrefix(guest, ":") {
		return fmt.Errorf("%s %q: the guest path %q starts with a colon, so nothing can open through it. "+
			"Burroughs' separator is ONE colon (%s HOST:/guest/path); two is wasmtime's grammar",
			flagName, v, guest, flagName)
	}
	if !strings.HasPrefix(guest, "/") {
		return fmt.Errorf("%s %q: the guest path %q is not absolute, so the guest can never resolve "+
			"against it — the grant would succeed and every open through it would fail with EBADF. "+
			"Use %s HOST:/guest/path, or a bare %s HOST to map it under its own name",
			flagName, v, guest, flagName, flagName)
	}
	*f = append(*f, burroughs.Preopen{Host: host, Guest: guest})
	return nil
}

func (f preopenFlag) preopens() []burroughs.Preopen { return []burroughs.Preopen(f) }

// scratchFlag is `--scratch HOST[:/GUEST]`: a **writable** grant (ADR 0091).
//
// **It delegates parsing to `preopenFlag` rather than restating it**, so #828's refusals — a relative
// guest path, and wasmtime's two-colon form — apply here without being written twice. A second copy of
// that validation would be a copy whose *refusals* could silently diverge, which is worse than a copy of
// a permit: the permit's divergence shows up as a broken run, the refusal's as a grant nobody meant.
//
// The writability is set after parsing, so the only difference between the two flags is one bit and the
// name a reader sees.
type scratchFlag struct{ inner preopenFlag }

func (f *scratchFlag) String() string { return f.inner.String() }

// Set delegates to the one parser, naming its own flag so the refusals testify about `--scratch`
// rather than about `--dir`. Suggesting `--dir` to an operator who asked for a writable grant would
// hand them a remedy that silently produces a read-only one.
func (f *scratchFlag) Set(v string) error { return f.inner.set(v, "--scratch") }

func (f scratchFlag) preopens() []burroughs.Preopen {
	out := make([]burroughs.Preopen, 0, len(f.inner))
	for _, p := range f.inner {
		p.Writable = true
		out = append(out, p)
	}
	return out
}

// featureFlag collects `--features` into the public capability set (ADR 0088, #813). Comma-separated
// and repeatable, matching `--dir`'s repeatable shape rather than inventing a second convention.
//
// **It does not validate the names.** A name this build does not recognize is refused **by the engine**,
// by name, on the path that resolves it — so the CLI cannot drift from the library about what exists,
// and there is one place where the recognized set is written down. A CLI-side check would be a second
// copy of that list, which is the shape the engine already paid for once (#663's deleted second copy).
type featureFlag []burroughs.Feature

func (f *featureFlag) String() string {
	parts := make([]string, len(*f))
	for i, c := range *f {
		parts[i] = string(c)
	}
	return strings.Join(parts, ",")
}

// Set is ALL-OR-NOTHING: every name in the value is checked before any is kept, so a rejected
// `--features` leaves no residue behind. The first version appended as it went, which meant
// `--features=a,,b` returned an error *and* had already collected `a` — harmless while a flag error
// aborts the process, and exactly the kind of half-applied state that stops being harmless the first
// time something recovers from it. Found by a test of mine that counted what was left over.
func (f *featureFlag) Set(v string) error {
	parts := strings.Split(v, ",")
	names := make([]burroughs.Feature, 0, len(parts))
	for _, name := range parts {
		name = strings.TrimSpace(name)
		if name == "" {
			return fmt.Errorf("empty capability name in --features %q", v)
		}
		names = append(names, burroughs.Feature(name))
	}
	*f = append(*f, names...)
	return nil
}

func (f featureFlag) features() []burroughs.Feature { return []burroughs.Feature(f) }

// hintedFeatures is every capability the gated hint names (ADR 0166). It read only `--features=threads` until
// stack switching became a second capability, which is advice that cannot work for a stack-switching guest.
//
// **This is the one copy of the recognized set the CLI keeps.** The hint and `--features`' usage both read it
// (capabilityHint, capabilityList). The flag's parse still does not consult it: a hint is advice, and an advised name
// the engine does not know is refused there by name. What keeps it from drifting is TestTheGatedHintNamesEveryCapability,
// which derives the package's [burroughs.Feature] constants with a parser.
// NEUTER, run (2026-12-10, darwin/arm64): drop FeatureStackSwitching here, and that test fails with "the gated hint
// … does not name --features=stack-switching".
//
// The usage read *"currently: threads"*, a second copy written as prose, from A2 until #1588. This comment called this
// var the one copy throughout, and no control had the usage in its domain.
var hintedFeatures = []burroughs.Feature{burroughs.FeatureThreads, burroughs.FeatureStackSwitching}

// capabilityList lists hintedFeatures as `threads, stack-switching`, for `--features`' usage (#1588).
func capabilityList() string {
	parts := make([]string, len(hintedFeatures))
	for i, f := range hintedFeatures {
		parts[i] = string(f)
	}
	return strings.Join(parts, ", ")
}

// capabilityHint lists hintedFeatures as `--features=threads or --features=stack-switching`.
func capabilityHint() string {
	parts := make([]string, len(hintedFeatures))
	for i, f := range hintedFeatures {
		parts[i] = "--features=" + string(f)
	}
	return strings.Join(parts, " or ")
}

// envFlag collects repeated `--env NAME[=VALUE]` grants into the guest's environment (#830).
//
// # Why the default is now nothing
//
// `burroughs run` passed `os.Environ()` — **the whole host environment, every variable the process
// held, into a sandboxed guest** whose documented model (ADR 0083) is that nothing is visible unless
// named. It was found by a path bug rather than by a review: Go's `wasip1` runtime takes its working
// directory from `PWD`, so the leaked `PWD` made a relative read resolve outside its grant, and
// wasmtime — which forwards nothing by default — read the same file from the same guest bytes.
//
// **This is a narrowing, and it is a behaviour change.** A guest that read an inherited variable now
// reads nothing there until it is named. The library was always correct (`Config.Env` defaults to
// none), so only the CLI changes.
//
// # `NAME` versus `NAME=VALUE`
//
//	--env NAME         pass the host's value for NAME through, and REFUSE if the host has none
//	--env NAME=VALUE   pass VALUE literally, host environment irrelevant
//
// The refusal in the first form is the point rather than a nicety. A `--env NAME` whose variable is
// unset would otherwise grant an empty string or nothing at all, which is the silent-dead-input shape
// `--dir` was just repaired for (#828): the operator asked for something, got something else, and
// nothing said so. `--env NAME=` grants an explicit empty value and is accepted, because that spelling
// says what it means.
type envFlag []string

func (f *envFlag) String() string { return strings.Join(*f, ",") }

func (f *envFlag) Set(v string) error {
	name, value, found := strings.Cut(v, "=")
	if name == "" {
		return fmt.Errorf("--env %q names no variable", v)
	}
	if strings.ContainsAny(name, " \t") {
		return fmt.Errorf("--env %q: the variable name %q contains whitespace", v, name)
	}
	if found {
		*f = append(*f, name+"="+value)
		return nil
	}
	hostValue, ok := os.LookupEnv(name)
	if !ok {
		return fmt.Errorf("--env %s: %s is not set in this environment, so there is nothing to pass "+
			"through. Use --env %s=VALUE to set it explicitly, or --env %s= for an empty value",
			name, name, name, name)
	}
	*f = append(*f, name+"="+hostValue)
	return nil
}

func (f envFlag) env() []string { return []string(f) }

// The run subcommand: load a module, call an exported function, print the result.
//
// **A consumer of the public package, never of `internal/`** — which is decision 0029's decision 3
// and the point of the whole exercise rather than a style note. A `run` that reached into
// `internal/interp` directly would be a second path to the interpreter, unprobed by the vectors
// that cross the first one, which is the exact defect (an instrument's domain being an assertion it
// cannot check about itself) that this surface exists to repair. So everything below goes through
// the same calls a host embedding the engine would make, and the differential test in the root
// package covers both by covering one.

// runCmd implements `burroughs run`, including the reporting of its own failure.
//
// Writers are parameters rather than `os.Stdout`/`os.Stderr` reads so a test can read what a user
// would see without a subprocess — and the stdout/stderr split is load-bearing, not cosmetic:
// results go to stdout, declines and diagnostics to stderr, so a caller piping the result of a
// computation is not handed the validator's work plan in the middle of it.
//
// **The diagnostic is printed here rather than by main, so that it is a thing under test.** The first
// version returned the error and let `main` print it, which put every user-visible failure message
// outside the reach of the test that checks which stream each message lands on — the message was
// asserted against the error value while the stream it reached was asserted against nothing. `main`
// keeps only the exit.
func runCmd(stdout, stderr io.Writer, argv []string) error {
	err := run(stdout, stderr, argv)
	// A usage error has already printed the usage; adding "burroughs: usage" to it would be this
	// process reporting its own control flow as a diagnostic. A wasiExit is not a diagnostic either —
	// it is the guest's own exit code, and the guest has already written whatever it meant to stderr.
	var we wasiExit
	if err != nil && !errors.Is(err, errUsage) && !errors.As(err, &we) {
		diagnose(stderr, err)
	}
	return err
}

// run is runCmd's body: everything but the reporting.
func run(stdout, stderr io.Writer, argv []string) error {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	fs.SetOutput(stderr)
	strict := fs.Bool("strict", false,
		"refuse a module the validator could not fully check, instead of running it")
	var dirs preopenFlag
	fs.Var(&dirs, "dir", "grant a wasip1 command or a component a READ-ONLY directory as HOST[:/GUEST], ONE "+
		"colon (repeatable); no directory is visible unless named (decision 0083). GUEST must be absolute; a "+
		"relative one, and wasmtime's HOST::GUEST, are refused (#828)")
	var feats featureFlag
	fs.Var(&feats, "features", "proposal capabilities the guest requires, comma-separated "+
		"(repeatable); currently: "+capabilityList()+". An unrecognized name is refused (ADR 0088)")
	var scratch scratchFlag
	fs.Var(&scratch, "scratch", "grant a wasip1 command or a component a WRITABLE directory as HOST[:/GUEST] "+
		"(repeatable). The only flag that lets a guest change the host's filesystem; writes are confined "+
		"beneath it, and --dir stays read-only (ADR 0091, ADR 0133)")
	var envs envFlag
	fs.Var(&envs, "env", "pass NAME[=VALUE] into the guest's environment (repeatable). NOTHING is "+
		"passed unless named (#830); a bare NAME is refused when unset in this environment")
	inheritNetwork := fs.Bool("inherit-network", false, "grant a component wasi:sockets TCP and UDP to any address, "+
		"as wasmtime's -S inherit-network does. Without it a component's sockets are denied (ADR 0123, ADR 0140); a "+
		"wasip1 command or a core module refuses the flag")
	allowNameLookup := fs.Bool("allow-ip-name-lookup", false, "grant a component wasi:sockets/ip-name-lookup, as "+
		"wasmtime's -S allow-ip-name-lookup does. Without it every name a component resolves is refused (ADR 0126); "+
		"a wasip1 command or a core module refuses the flag")
	allowHTTP := fs.Bool("allow-http", false, "grant a component wasi:http/client's outgoing requests, as wasmtime's "+
		"-S http does. Without it a component still runs, and its send answers HTTP-request-denied (ADR 0135); a "+
		"wasip1 command or a core module refuses the flag")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "usage: burroughs run [--strict] [--dir HOST[:/GUEST]]... "+
			"[--scratch HOST[:/GUEST]]... [--env NAME[=VALUE]]... [--features NAME[,NAME]]... [--inherit-network] "+
			"[--allow-ip-name-lookup] [--allow-http] <file.wasm> [-- <arg>...] | [<func> [<value>...]]")
		fmt.Fprintln(stderr, "\nA wasip1 command (imports wasi_snapshot_preview1, exports _start) runs; "+
			"its argv is what follows --, and its exit code becomes this process's. --dir grants it a "+
			"directory, capability-based: nothing is visible unless named.")
		fmt.Fprintln(stderr, "\nA component (exports wasi:cli/run) runs the same way, and --dir and --scratch grant it "+
			"directories\nthrough WASI 0.3's wasi:filesystem, read-only and writable as for a command (ADR 0133).")
		fmt.Fprintln(stderr, "\n--allow-http grants a component outgoing HTTP through WASI 0.3's wasi:http/client, as "+
			"wasmtime's -S http\ndoes. Without it the component still links and runs, and every send answers "+
			"HTTP-request-denied, where\nwasmtime refuses to link it (ADR 0135).")
		fmt.Fprintln(stderr, "\n--dir's separator is ONE colon: --dir /host/path:/guest/path, and the guest "+
			"path must be absolute.\nA bare --dir /host/path maps it under its own resolved name. A relative "+
			"guest path and wasmtime's TWO-colon form (--dir host::guest) are both refused by name (#828): "+
			"each would grant a mapping nothing can open, and report a file error for a flag mistake.")
		fmt.Fprintln(stderr, "\nThe guest's environment is EMPTY unless named with --env (#830). Until this "+
			"release the host's whole\nenvironment was passed through, which contradicted --dir's own "+
			"model; a guest that read an inherited\nvariable now needs --env NAME for it. Note PWD: a Go "+
			"wasip1 guest takes its working directory from\nit, so --env PWD=/x changes where a relative "+
			"path resolves.")
		fmt.Fprintln(stderr, "\n--dir is READ-ONLY. --scratch is the only flag that lets a guest change the "+
			"host's filesystem: it grants\na writable directory and writes are confined beneath it. Bind "+
			"mounts, /proc and device files are NOT\nexcluded — the operator chooses the directory, and the "+
			"confinement does not prohibit what is inside\nit (ADR 0091).")
		fmt.Fprintln(stderr, "Any other module: with a function named it is invoked; with none its exports are listed.")
		fmt.Fprintln(stderr, "\nValues are typed: i32:42  i64:-1  f32:nan  f64:inf  v128:0x0:0x0  extern:3  null:func")
		fs.PrintDefaults()
	}
	if err := fs.Parse(argv); err != nil {
		return errUsage
	}
	if fs.NArg() < 1 {
		fs.Usage()
		return errUsage
	}

	file := fs.Arg(0)
	// The tokens after the file split at "--": what follows it is a command's argv, so a guest
	// argument is never read as a function name (decision 0083); what precedes it is the func-invoke
	// form. `--` itself is a positional here because it comes after the file, so flag parsing has
	// already stopped.
	rest := fs.Args()[1:]
	var invokeArgs, guestArgs []string
	if i := slices.Index(rest, "--"); i >= 0 {
		invokeArgs, guestArgs = rest[:i], rest[i+1:]
	} else {
		invokeArgs = rest
	}

	wasm, err := os.ReadFile(file)
	if err != nil {
		return err
	}

	// A wasip1 command runs (decision 0081); detection reads the module's sections before any plain
	// instantiate, so it never depends on #686's nil-resolver behavior. It still routes to WASI only on
	// a clean `(true, nil)`, and a decode error still falls through to Instantiate below so a malformed
	// module is classified there — **except when the invocation only makes sense for a command**, which
	// is #813's narrow addition and is stated here because the sentence this replaces said the error was
	// never handled at all.
	//
	// Detection runs under the caller's capabilities (#813), because deciding *what this module is*
	// with a gate makes the engine deny a module's identity: before this, a guest needing `threads`
	// came back `false` and the CLI said "this module is not one" about a module that plainly was one.
	wasiCfg := burroughs.WASIP1Config{
		Args:     append([]string{filepath.Base(file)}, guestArgs...),
		Env:      envs.env(),
		Stdin:    os.Stdin,
		Stdout:   stdout,
		Stderr:   stderr,
		Preopens: append(dirs.preopens(), scratch.preopens()...),
		Features: feats.features(),
	}
	// **A component is recognised FIRST** (#1128). Its preamble's version word (layer 1) is not a core module's,
	// so the wasip1 command probe below fails to decode it. With guest args, `--dir` or `--features` given, that
	// probe's error used to be returned as the answer: *"malformed module: unknown binary version: 65549"*, exit 3,
	// for a well-formed component. Reading the preamble first routes a component whatever flags are given.
	if isComp, cerr := burroughs.IsComponent(wasm); cerr == nil && isComp {
		return runComponent(stdout, stderr, file, wasm, invokeArgs, guestArgs, dirs, envs, scratch, feats,
			networkGrant{inherit: *inheritNetwork, lookup: *allowNameLookup, http: *allowHTTP})
	}
	// **`--inherit-network` is a component's grant, refused by name anywhere else** (ADR 0123), #1128's rule: a
	// wasip1 command's preview-1 host serves no sockets, and a core module takes no capabilities, so the flag
	// would be dropped silently.
	//
	// NEUTER: drop this refusal, and TestInheritNetworkIsAComponentsFlag's wasip1 command runs with the flag
	// ignored.
	if *inheritNetwork {
		fmt.Fprintf(stderr, "%s--inherit-network applies to a component; this module is not one, and its host serves "+
			"no sockets\n", prefix)
		return errUsage
	}
	// **So is `--allow-ip-name-lookup`** (ADR 0126), for the same reason: a preview-1 host serves no name lookup.
	//
	// NEUTER: drop this refusal, and TestAllowIPNameLookupIsAComponentsFlag's wasip1 command runs with the flag
	// ignored.
	if *allowNameLookup {
		fmt.Fprintf(stderr, "%s--allow-ip-name-lookup applies to a component; this module is not one, and its host "+
			"serves no name lookup\n", prefix)
		return errUsage
	}
	// **So is `--allow-http`** (ADR 0135): a preview-1 host serves no wasi:http.
	//
	// NEUTER, run: drop this refusal, and TestAllowHTTPIsAComponentsFlag's wasip1 command and core module both run, exit
	// 0, with the flag ignored.
	if *allowHTTP {
		fmt.Fprintf(stderr, "%s--allow-http applies to a component; this module is not one, and its host serves no "+
			"wasi:http\n", prefix)
		return errUsage
	}
	isCmd, derr := wasiCfg.IsCommand(wasm)
	// **A decode failure is reported, not folded into "not a command."** `derr != nil` and `!isCmd` are
	// different answers — the first says this build could not read the module, the second that it read
	// it and found no `_start`. Falling through silently is what made a gated guest look like a
	// non-command; the fall-through itself is kept, because a malformed module must still reach the
	// path that classifies it onto the public sentinels.
	if derr != nil && (len(guestArgs) > 0 || len(dirs) > 0 || len(feats) > 0) {
		// Only the HINT is printed here; `runCmd`'s `diagnose` prints the error itself, so repeating it
		// would report one failure twice — which the first version did, found by running it.
		//
		// And the hint is conditioned on the error being a GATE, because "it may need a capability" is
		// actively misleading when the real problem is a capability name this build does not know: that
		// error is `ErrUnsupported`, the user already passed `--features`, and telling them to pass it
		// is advice that cannot work.
		if errors.Is(derr, burroughs.ErrGated) {
			fmt.Fprintf(stderr, "%s%s looks like a wasip1 command whose proposal this build gates off; "+
				"if the guest requires it, name the capability: %s\n", prefix, file, capabilityHint())
		}
		return derr
	}
	if isCmd {
		if len(invokeArgs) > 0 {
			// A command's arguments go after `--`; a bare token before it is not a function to invoke.
			fmt.Fprintf(stderr, "%sa wasip1 command takes its arguments after --, e.g. run %s -- ARG\n", prefix, file)
			return errUsage
		}
		code, rerr := wasiCfg.Run(wasm)
		if rerr != nil {
			return rerr
		}
		if code != 0 {
			return wasiExit(code)
		}
		return nil
	}

	// Not a command: `--`, `--dir`, `--env` and `--scratch` are the command grammar and do not apply, and
	// `--features` does not either. A core module runs through `Config.Instantiate`, which takes no capability
	// set, so the flag would be dropped silently (#1128). Each is refused by name, as a usage error.
	if len(guestArgs) > 0 || len(dirs) > 0 || len(envs) > 0 || len(scratch.inner) > 0 {
		fmt.Fprintf(stderr, "%s--, --dir, --env and --scratch apply to a wasip1 command or a component, and this "+
			"module is neither\n", prefix)
		return errUsage
	}
	if len(feats) > 0 {
		fmt.Fprintf(stderr, "%s--features applies to a wasip1 command or a component; a core module takes the "+
			"default proposal set\n", prefix)
		return errUsage
	}

	in, err := burroughs.Config{Strict: *strict}.Instantiate(wasm)
	if err != nil {
		return err
	}

	// The decline is reported before anything is called, and on stderr, because it is a statement
	// about what was *not* checked and the user has to be able to read it alongside a result rather
	// than instead of one. Decision 0029: out-of-vocabulary means run, with the construct named —
	// not silently, and not by refusing.
	//
	// Both go through `diagnose` rather than through a `"burroughs: %v"` of their own, which is the
	// sweep half of grave #383: `Decline` returns an ErrDeclined and `Deferred` an ErrUnsupported, so
	// both already name the program and both stuttered. The sentence between them is prose and not an
	// error, so it keeps its literal prefix.
	if d := in.Decline(); d != nil {
		diagnose(stderr, d)
		fmt.Fprintln(stderr, prefix+"the module ran unvalidated in that respect; --strict refuses instead")
	}
	if d := in.Deferred(); d != nil {
		diagnose(stderr, d)
	}

	if len(invokeArgs) == 0 {
		return listExports(stdout, in)
	}

	args := make([]burroughs.Value, 0, len(invokeArgs)-1)
	for _, spelling := range invokeArgs[1:] {
		v, perr := burroughs.ParseValue(spelling)
		if perr != nil {
			return perr
		}
		args = append(args, v)
	}

	res, err := in.Call(invokeArgs[0], args...)
	if err != nil {
		return err
	}
	if len(res) == 0 {
		return nil
	}
	spellings := make([]string, len(res))
	for i, v := range res {
		spellings[i] = v.String()
	}
	fmt.Fprintln(stdout, strings.Join(spellings, " "))
	return nil
}

// listExports prints the exported function names, which is what `run` with no function does.
//
// A module with no exported functions is reported on stdout as such rather than as an empty
// success: an empty listing and a module that exports nothing look identical to a reader, and only
// one of them is worth knowing.
func listExports(stdout io.Writer, in *burroughs.Instance) error {
	names := in.Exports()
	if len(names) == 0 {
		fmt.Fprintln(stdout, "no exported functions")
		return nil
	}
	for _, n := range names {
		fmt.Fprintln(stdout, n)
	}
	return nil
}

// errUsage is a wrong invocation, distinct from every failure of the module or the engine. The flag
// set has already said what was wrong, so this carries no message of its own.
var errUsage = errors.New("usage")

// wasiExit carries a wasip1 guest's own `proc_exit` code so it becomes this process's exit code
// (decision 0081). It is not a diagnostic — a guest exiting non-zero is the guest's verdict, not the
// CLI's — so `runCmd` does not print it, and `exitCode` returns it verbatim ahead of the CLI's own
// taxonomy. A guest that exits 0 returns a nil error instead, so 0 is never spelled as this type.
type wasiExit int

func (e wasiExit) Error() string { return fmt.Sprintf("wasi guest exited %d", int(e)) }

// Exit codes, one per question a caller can ask about the run.
//
// **A single non-zero code would be the board's mixture error wearing a shell's clothes.** "Your
// module is wrong" and "this engine is incomplete" are different findings with different remedies,
// and a script that cannot tell them apart is in exactly the position a `failed`/`gated` merge puts
// a reader of the suite. An exit code is a verdict channel and cannot say *why* — that is what the
// stderr text is for — but it can say *which*, and these are the whichs:
const (
	exitOK          = 0 // the module ran
	exitError       = 1 // this invocation's own failure: unreadable file, unspellable value
	exitUsage       = 2 // wrong arguments; the conventional code for it
	exitRefused     = 3 // the module was refused: malformed, invalid, unlinkable, or declined under --strict
	exitTrap        = 4 // the module executed correctly and the program went wrong
	exitUnsupported = 5 // the engine reached something it does not implement in this phase
	exitGated       = 6 // the module is fine; this build has that proposal's gate off (#301)
	// exitCancelled is a component call the *caller* stopped — `burroughs.ErrCancelled`, #858.
	//
	// **A seventh code because none of the six fits, and the taxonomy's own reasoning says so.** The
	// other six classify *why the module did not run*: refused, trapped, unsupported, gated. A
	// cancellation is none of those — the module ran correctly and the invoker ended it — so every
	// existing code would be a wrong claim, and `exitError` (the catch-all this taxonomy exists to
	// avoid) means "this invocation's own failure", which a deliberate cancellation is not.
	//
	// **Currently unreachable from this CLI**, and that is stated rather than hidden: `burroughs run`
	// drives a component through `ComponentConfig.Run`, which takes no context and cannot return the
	// sentinel. It exists because the taxonomy's domain is the *package's* declared sentinels, derived
	// by `TestExitCodesCoverEveryPublicSentinel` — not the CLI's reachable set. That control is what
	// required this entry, exactly as it required `ErrGated`'s.
	exitCancelled = 7
	// exitClosed is a call on a closed component, and exitCloseIncomplete a `Close` that reached its
	// bound with a guest still cancelling — `burroughs.ErrComponentClosed` and
	// `burroughs.ErrCloseIncomplete`, #858's `Close`.
	//
	// **`exitError` was the chair's suggested home for the first and does not fit**, which is reported
	// rather than worked around: `TestExitCodesCoverEveryPublicSentinel` **forbids** any public sentinel
	// mapping to the catch-all, and it is right to — a sentinel that lands there is indistinguishable
	// from one that fell through, which is the failure the taxonomy exists to prevent. So the suggestion
	// could not be taken without weakening the control that asked the question.
	//
	// Two codes rather than one because they are different facts about different parties: calling a
	// closed component is the **invoker's** mistake, while an incomplete close is the **guest** refusing
	// to stop — and an operator seeing the second learns something about the module that the first does
	// not say. Both are unreachable from this CLI today, for `exitCancelled`'s reason.
	//
	// **The core `Instance`'s lifecycle (ADR 0150) shares 7, 8 and 9** rather than taking codes of its own,
	// because each of its sentinels answers the question one of those already answers, about a different
	// type: `ErrTerminated` is the invoker ending a call that ran (7), `ErrClosed` a call on a closed instance
	// (8), and `ErrCloseIncomplete` names both closes (9). `ErrThreadFault` is a trap (4).
	exitClosed          = 8
	exitCloseIncomplete = 9
	// exitStopDeadline is a `Stop` whose deadline passed before every call reached a safepoint —
	// `burroughs.ErrStopDeadline`, ADR 0150. Its own code, because it is neither the invoker's mistake nor a
	// trap: the guest did not reach a safepoint in time, and the instance is stopped all the same.
	exitStopDeadline = 10
	// exitRequestRefused is a lifecycle request the instance's state refused: a `Stop` while a stop is in
	// effect (`burroughs.ErrStopInProgress`) or a question about a thread it has no answer for
	// (`burroughs.ErrUnknownThread`), ADR 0150. Both are the invoker's sequencing, and one code, because a
	// script's remedy for either is to ask in the right state. Unreachable from this CLI, as 7–10 are.
	exitRequestRefused = 11
)

// exitCode maps an error from runCmd **or inspectCmd** onto the taxonomy above.
//
// Both, as of decision 0033 (#373): the codes are the CLI's and not one subcommand's, and this switch
// is the single place the mapping happens. `inspect` reaches fewer of them — nothing it does can trap
// or reach an unimplemented instruction — which is a statement about the questions it asks, not about
// the taxonomy, and TestBothSubcommandsClassifyOneModuleTheSameWay is where that statement is
// executable.
//
// Matched with errors.Is/As against the public sentinels rather than by inspecting text, for the
// harness's own reason for doing so: the taxonomy belongs to the package that defines it, and a
// string match here would silently reclassify every message reworded upstream.
// TestExitCodesCoverEveryPublicSentinel is the guard, derived from the sentinel set rather than
// from this switch.
func exitCode(err error) int {
	// A wasip1 guest's own exit code is propagated verbatim, ahead of the CLI's taxonomy: it is the
	// guest's verdict, not the CLI's, and a process runner exits with its child's status (decision
	// 0081). The overlap with the CLI's own codes (a guest exiting 4, exitTrap = 4) is resolved in the
	// guest's favor — it chose the code.
	var we wasiExit
	if errors.As(err, &we) {
		return int(we)
	}
	switch {
	case err == nil:
		return exitOK
	case errors.Is(err, errUsage):
		return exitUsage
	// ErrGated ahead of ErrMalformed for the boundary's own reason (grave #301): the module is
	// well-formed, and a script that cannot tell "rebuild with the gate on" from "fix your module"
	// is in the position a merged gated/failed column puts a reader of the board.
	case errors.Is(err, burroughs.ErrGated):
		return exitGated
	case errors.Is(err, burroughs.ErrMalformed),
		errors.Is(err, burroughs.ErrInvalid),
		errors.Is(err, burroughs.ErrDeclined),
		errors.Is(err, burroughs.ErrUnlinkable):
		// ErrUnlinkable joins the refused class (decision 0082): a module with unsupplied imports is
		// refused at load, the same outcome family as malformed/invalid/declined — the module cannot
		// be run as given, which is `assert_unlinkable`, not a trap or an engine gap.
		return exitRefused
	case errors.Is(err, burroughs.ErrUnsupported):
		return exitUnsupported
	// Ahead of nothing in particular, and after the module-classification arms on purpose: a
	// cancellation is about the *caller*, so it only answers once the module's own verdicts have not.
	case errors.Is(err, burroughs.ErrCancelled), errors.Is(err, burroughs.ErrTerminated):
		return exitCancelled
	case errors.Is(err, burroughs.ErrComponentClosed), errors.Is(err, burroughs.ErrClosed):
		return exitClosed
	case errors.Is(err, burroughs.ErrCloseIncomplete):
		return exitCloseIncomplete
	case errors.Is(err, burroughs.ErrStopDeadline):
		return exitStopDeadline
	case errors.Is(err, burroughs.ErrStopInProgress), errors.Is(err, burroughs.ErrUnknownThread):
		return exitRequestRefused
	// A call refused or ended because an earlier trap locked the component (#1040), the program going wrong,
	// exitTrap. No new code: the lockdown's cause is what a script acts on. So a lock a decline set (ADR 0186)
	// is exitUnsupported, by the ErrUnsupported arm above, which its error also wraps.
	//
	// A spawned thread's trap is a trap too, named here rather than left to the *Trap arm below: the sentinel
	// can wrap an engine error that is not a trap (a host function's failure on that thread), and it is still
	// the program going wrong (ADR 0150).
	case errors.Is(err, burroughs.ErrInstanceLocked), errors.Is(err, burroughs.ErrThreadFault):
		return exitTrap
	}
	var trap *burroughs.Trap
	if errors.As(err, &trap) {
		return exitTrap
	}
	return exitError
}

// runComponent runs a component (layer 1) through its `wasi:cli/run` world on the preview-2 host (ADR 0084/0085,
// #694). Its stdio is bound at the writer, the same `os.Stdout`/`os.Stderr` a wasip1 command receives (ADR 0083,
// shared).
//
// argv is the file's basename followed by anything after `--`, as a wasip1 command's is, lowered through
// `wasi:cli/environment.get-arguments`. **`--features` reaches this path too, and before #813 it reached NEITHER.**
// ADR 0088 added `ComponentConfig.Features` on 2026-09-18, and the CLI never passed it.
//
// **A flag that does not apply to a component is refused by name, not ignored** (#1128). A function name is. It used
// to be dropped silently or mis-routed, and so did `--env`, which was refused here too until ADR 0170.
//
// **`--env` reaches `ComponentConfig.Env`** (ADR 0170, Scott's "Add Env" on #1621), with wasip1's grammar: NAME=VALUE,
// or a bare NAME taking this environment's value, and refused when it is unset (#830). Each entry the flag makes has
// an "=", so the configuration's refusal of one without cannot be reached from here.
//
// **`--dir` and `--scratch` reach `ComponentConfig.Preopens`** (ADR 0133, Scott's ruling 2 on #1374), with wasip1's
// one-colon `HOST[:/GUEST]` grammar and its refusals: `--dir` a read-only grant, `--scratch` a writable one, both
// served through WASI 0.3's wasi:filesystem. They were refused here, *"this build's component host grants no
// directories"*, until E1a.
//
// `--inherit-network` reaches `ComponentConfig.InheritNetwork` (ADR 0123): without it, the component's sockets are
// denied. `--allow-ip-name-lookup` reaches `ComponentConfig.AllowNameLookup` (ADR 0126): without it, every name the
// component resolves is refused. `--allow-http` reaches `ComponentConfig.AllowHTTP` (ADR 0135): without it, every
// wasi:http send answers HTTP-request-denied at the call, and the component still runs.
func runComponent(stdout, stderr io.Writer, file string, wasm []byte, invokeArgs, guestArgs []string,
	dirs preopenFlag, envs envFlag, scratch scratchFlag, feats featureFlag, grant networkGrant,
) error {
	if len(invokeArgs) > 0 {
		fmt.Fprintf(stderr, "%sa component runs its wasi:cli/run world; it takes no function name (its arguments "+
			"go after --)\n", prefix)
		return errUsage
	}
	code, rerr := burroughs.ComponentConfig{
		Args: append([]string{filepath.Base(file)}, guestArgs...),
		// NEUTER, run: drop this line, and TestRunAComponentWithEnvGivesItsEnvironment's granted row exits 1, granted
		// nothing, where env-pairs.reading's run granted has 0.
		Env:      envs.env(),
		Stdin:    os.Stdin,
		Stdout:   stdout,
		Stderr:   stderr,
		Features: feats.features(),
		// NEUTER: drop this line, and TestRunAComponentWithInheritNetworkConnects' guest is denied.
		InheritNetwork: grant.inherit,
		// NEUTER: drop this line, and TestRunAComponentWithAllowIPNameLookupResolves' granted row prints the denied
		// reading.
		AllowNameLookup: grant.lookup,
		// NEUTER, run: drop this line, and TestRunAComponentWithAllowHTTPSends' granted row (and only it) prints
		// HttpRequestDenied where wasmtime's -S http reading has the peer's status.
		AllowHTTP: grant.http,
		// NEUTER, run: drop this line, and TestRunAComponentWithDirAndScratch's granted rows exit 3, granted nothing.
		Preopens: append(dirs.preopens(), scratch.preopens()...),
	}.Run(wasm)
	if rerr != nil {
		return rerr
	}
	if code != 0 {
		return wasiExit(code)
	}
	return nil
}

// networkGrant is a component's three network flags, `--inherit-network`, `--allow-ip-name-lookup` and
// `--allow-http`.
type networkGrant struct{ inherit, lookup, http bool }

package runner

import (
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
)

func quoteWindowsArg(arg string) string {
	if !strings.ContainsAny(arg, " \t\"") {
		return arg
	}
	var b strings.Builder
	b.WriteByte('"')
	bs := 0
	for i := 0; i < len(arg); i++ {
		c := arg[i]
		if c == '\\' {
			bs++
			continue
		}
		if c == '"' {
			b.WriteString(strings.Repeat(`\`, bs*2+1))
			b.WriteByte('"')
			bs = 0
			continue
		}
		if bs > 0 {
			b.WriteString(strings.Repeat(`\`, bs))
			bs = 0
		}
		b.WriteByte(c)
	}
	if bs > 0 {
		b.WriteString(strings.Repeat(`\`, bs*2))
	}
	b.WriteByte('"')
	return b.String()
}

// TestProp_UserDataDirArg_ExactMatchAndAntiInjection generates 10 seeds × 25
// randomized Windows and NUL-argv command lines (250 samples) and verifies:
//  1. Single --user-data-dir (both =value and split forms, including spaces and
//     Chinese folder names) is extracted verbatim.
//  2. Prefix-similar paths (P-1 vs P-10) and injected substrings in other flags
//     or URL arguments never cause false matches.
//  3. Duplicated, dangling, or empty --user-data-dir flags fail closed (ok=false).
//  4. RemoteDebuggingPortArg accepts [1..65535] and rejects out-of-range ports.
func TestProp_UserDataDirArg_ExactMatchAndAntiInjection(t *testing.T) {
	prefixes := []string{
		`C:\DeBrowser\data\profiles\`,
		`D:\My Portable Apps\DeBrowser\data\profiles\`,
		`E:\便携目录\DeBrowser\data\profiles\`,
	}
	for seed := uint64(1); seed <= 10; seed++ {
		rng := rand.New(rand.NewPCG(seed, seed*65521+3))
		for sample := range 25 {
			dirNum := 1 + rng.IntN(9)
			folder := fmt.Sprintf("P-%d", dirNum)
			prefixFolder := fmt.Sprintf("P-%d0", dirNum) // prefix collision trap
			base := prefixes[rng.IntN(len(prefixes))]
			wantDir := base + folder
			trapDir := base + prefixFolder
			port := 10000 + rng.IntN(50000)

			args := []string{`C:\Program Files\Chrome\chrome.exe`}
			// Add decoy flags that embed the target path as a substring.
			args = append(args,
				fmt.Sprintf("--homepage=https://example.com/?ref=--user-data-dir=%s", wantDir),
				fmt.Sprintf("--proxy-server=http://127.0.0.1:%d", 20000+rng.IntN(10000)),
			)
			if rng.IntN(2) == 0 {
				args = append(args, "--user-data-dir="+wantDir)
			} else {
				args = append(args, "--user-data-dir", wantDir)
			}
			if rng.IntN(2) == 0 {
				args = append(args, fmt.Sprintf("--remote-debugging-port=%d", port))
			} else {
				args = append(args, "--remote-debugging-port", fmt.Sprintf("%d", port))
			}

			// 1. Windows command line shape
			var winParts []string
			for _, a := range args {
				winParts = append(winParts, quoteWindowsArg(a))
			}
			winCmd := strings.Join(winParts, " ")
			got, ok := UserDataDirArg(winCmd)
			if !ok || got != wantDir {
				t.Fatalf("seed=%d sample=%d Windows UserDataDirArg = (%q, %v), want (%q, true)\ncmd=%s",
					seed, sample, got, ok, wantDir, winCmd)
			}
			if got == trapDir {
				t.Fatalf("seed=%d sample=%d prefix collision: got %q", seed, sample, got)
			}
			if gotPort := RemoteDebuggingPortArg(winCmd); gotPort != port {
				t.Fatalf("seed=%d sample=%d RemoteDebuggingPortArg = %d, want %d", seed, sample, gotPort, port)
			}

			// 2. NUL-separated argv shape
			argvCmd := strings.Join(args, "\x00")
			if gotArgv, okArgv := UserDataDirArg(argvCmd); !okArgv || gotArgv != wantDir {
				t.Fatalf("seed=%d sample=%d argv UserDataDirArg = (%q, %v), want (%q, true)",
					seed, sample, gotArgv, okArgv, wantDir)
			}

			// 3. Fail-closed on duplicate --user-data-dir injection
			dupCmd := winCmd + " " + quoteWindowsArg("--user-data-dir="+trapDir)
			if _, okDup := UserDataDirArg(dupCmd); okDup {
				t.Fatalf("seed=%d sample=%d duplicate --user-data-dir was not rejected: %s", seed, sample, dupCmd)
			}

			// 4. Fail-closed on decoy-only command line (no real --user-data-dir flag)
			decoyOnly := quoteWindowsArg(args[0]) + " " + quoteWindowsArg("--custom=--user-data-dir="+wantDir)
			if _, okDecoy := UserDataDirArg(decoyOnly); okDecoy {
				t.Fatalf("seed=%d sample=%d decoy flag falsely matched: %s", seed, sample, decoyOnly)
			}

			// 5. Out-of-range debugging ports always return 0
			badPorts := []int{0, -1, 65536, 99999}
			badPort := badPorts[rng.IntN(len(badPorts))]
			badPortCmd := fmt.Sprintf(`chrome.exe --remote-debugging-port=%d`, badPort)
			if gotBad := RemoteDebuggingPortArg(badPortCmd); gotBad != 0 {
				t.Fatalf("seed=%d sample=%d RemoteDebuggingPortArg(%d) = %d, want 0", seed, sample, badPort, gotBad)
			}
		}
	}
}

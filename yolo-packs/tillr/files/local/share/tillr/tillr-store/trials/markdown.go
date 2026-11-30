package trials

import (
	"fmt"
	"sort"
	"strings"
)

func spread(xs []float64) string {
	if len(xs) == 0 {
		return "-"
	}
	c := append([]float64(nil), xs...)
	sort.Float64s(c)
	return fmt.Sprintf("%.1f (%.1f to %.1f)", c[len(c)/2], c[0], c[len(c)-1])
}

func yesno(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

// Markdown renders the measurements as the tables of docs/reference/tillr-storage-trials.md.
// Every time is a median over the rounds with the range beside it; none is judged.
func (r *Results) Markdown() string {
	var b strings.Builder
	w := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	w("File system: %s, %s, %d MiB free before the run.", r.FSBefore.FSType, r.FSBefore.MountOpts, r.FSBefore.FreeBytes>>20)
	for _, c := range r.FSBefore.Checks {
		w("- %s: %s", c.Name, yesno(c.OK))
	}
	if t := r.Trial1; t != nil {
		w("\n### Trial 1: burst workload\n")
		w("| Structure | Rounds | Writes per run | Wall ms | Lock errors | Other errors | Acked writes | Lost | Applied twice |")
		w("| :--- | ---: | ---: | :--- | ---: | ---: | ---: | ---: | ---: |")
		for _, s := range allStructs {
			var wall []float64
			var writes, lock, errs, acked, lost, dup int
			n := 0
			for _, x := range t.Burst {
				if x.Structure == s {
					n++
					wall = append(wall, x.WallMS)
					writes = x.Writes
					lock += x.LockErrors
					errs += x.Errors - x.LockErrors
					acked += x.Acked
					lost += x.Lost
					dup += x.Duplicated
				}
			}
			w("| %s | %d | %d | %s | %d | %d | %d | %d | %d |", s, n, writes, spread(wall), lock, errs, acked, lost, dup)
		}
		w("\n### Trial 1: 20-way claim race\n")
		w("| Structure | Rounds | Nodes | Claimers | Claimed | Double claims | Unclaimed | Lock errors | Wall ms |")
		w("| :--- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | :--- |")
		for _, s := range allStructs {
			var wall []float64
			var nodes, cl, claimed, dbl, un, lock, n int
			for _, x := range t.Race {
				if x.Structure == s {
					n++
					wall = append(wall, x.WallMS)
					nodes, cl = x.Nodes, x.Claimers
					claimed += x.Claimed
					dbl += x.DoubleClaims
					un += x.Unclaimed
					lock += x.LockErrors
				}
			}
			w("| %s | %d | %d | %d | %d | %d | %d | %d | %s |", s, n, nodes, cl, claimed, dbl, un, lock, spread(wall))
		}
		w("\n### Trial 1: random SIGKILL recovery\n")
		w("| Structure | Rounds x kill rounds | Victims killed | Acked writes | Lost | Applied twice | Rounds with a sequence gap | Torn tails cut | Open errors | Wall ms |")
		w("| :--- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | :--- |")
		for _, s := range allStructs {
			var wall []float64
			var rounds, kills, acked, lost, dup, gap, torn, errs, n int
			for _, x := range t.Kill {
				if x.Structure == s {
					n++
					wall = append(wall, x.WallMS)
					rounds += x.Rounds
					kills += x.Kills
					acked += x.Acked
					lost += x.Lost
					dup += x.Duplicated
					gap += x.GapRounds
					torn += x.TornCuts
					errs += x.Errors
				}
			}
			w("| %s | %d x %d | %d | %d | %d | %d | %d | %d | %d | %s |", s, n, rounds/max(n, 1), kills, acked, lost, dup, gap, torn, errs, spread(wall))
		}
		w("\n### Trial 1: throwaway test-store creation\n")
		w("| Structure | Stores per round | Median create-item-close ms | Slowest ms | Bytes on disk | Files |")
		w("| :--- | ---: | :--- | :--- | ---: | ---: |")
		for _, s := range allStructs {
			var med, mx []float64
			var stores int
			var bytes int64
			var files int
			for _, x := range t.TestStore {
				if x.Structure == s {
					med, mx = append(med, x.MedianMS), append(mx, x.MaxMS)
					stores, bytes, files = x.Stores, x.Bytes, x.Files
				}
			}
			w("| %s | %d | %s | %s | %d | %d |", s, stores, spread(med), spread(mx), bytes, files)
		}
		w("\n### Trial 1: writer startup\n")
		w("| Structure | Volume | Items | Events | Store bytes | Files | Start to first answer ms | Store open ms | Populate ms (once) |")
		w("| :--- | ---: | ---: | ---: | ---: | ---: | :--- | :--- | ---: |")
		for _, v := range r.Options.Volumes {
			for _, s := range []string{StructB, StructL} {
				var start, open []float64
				var row StartupRow
				for _, x := range t.Startup {
					if x.Structure == s && x.Volume == v {
						start, open = append(start, x.StartMS), append(open, x.StoreOpenMS)
						if x.PopulateMS > 0 {
							row.PopulateMS = x.PopulateMS
						}
						row.Items, row.Events, row.StoreBytes, row.Files = x.Items, x.Events, x.StoreBytes, x.Files
					}
				}
				w("| %s | %dx | %d | %d | %d | %d | %s | %s | %.0f |", s, v, row.Items, row.Events, row.StoreBytes, row.Files, spread(start), spread(open), row.PopulateMS)
			}
		}
	}
	if t := r.Trial2; t != nil {
		w("\n### Trial 2: a stuck writer\n")
		for _, s := range t.Scenarios {
			w("- **%s, %s** (%s): writer state %s, %d ms of CPU in 500 ms. A write during it: %s. A read: %s. Notice: %q. Direct log read: %s. Second writer ran: %s (exited in %.0f ms, lock holder unchanged: %s). After resume: %.0f ms to answer; abandoned write applied: %s. Restart to first write: %.0f ms. Acknowledged writes lost: %d (of %d).",
				s.Structure, s.Scenario, s.How, s.WriterState, s.CPUMSIn500MS, s.WriteDuring, s.ReadDuring, s.ClientNotice, orDash(s.DirectLogRead),
				yesno(s.SecondWriterRan), s.SecondWriterMS, yesno(s.LockHolderSame), s.ResumeAnswerMS, orDash(s.AbandonedApplied), s.RestartMS, s.LostAcks, s.AckedBefore)
		}
	}
	if t := r.Trial3; t != nil {
		w("\n### Trial 3: cross-item acts\n")
		w("| Structure | Act | Writes | Kill points | Converged | After the first write and a kill the store held |")
		w("| :--- | :--- | ---: | ---: | ---: | :--- |")
		for _, a := range t.Acts {
			w("| %s | %s | %d | %d | %d | %s |", a.Structure, a.Act, a.Writes, a.Kills, a.Converged, a.Between)
		}
		w("\n%d kill points, %d counterexamples.", t.KillPoints, t.Counterexamples)
	}
	if t := r.Trial4; t != nil {
		w("\n### Trial 4: out-of-process readers\n")
		w("| Structure | Reader | Workload writes | Reader processes | Events delivered | Duplicates | Out of order | Reads stopped at a gap | Missing at end | Item reads | Item mismatches | Mean reader process ms |")
		w("| :--- | :--- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |")
		for _, x := range t.Rows {
			w("| %s | %s | %d | %d | %d | %d | %d | %d | %d | %d | %d | %.1f |", x.Structure, x.Reader, x.Writes, x.ReaderRuns, x.EventsRead, x.Duplicates, x.OutOfOrder, x.GapStops, x.MissingAtEnd, x.ItemReads, x.ItemMismatches, x.MeanReaderMS)
		}
	}
	if t := r.Trial5; t != nil {
		w("\n### Trial 5: simulated machine crash\n")
		w("- Rounds: %d, over a store of %d writes in %d logs.", t.Rounds, t.Writes, t.Logs)
		w("- Recovered to a state the store once held: %d. Did not: %d.", t.Recovered, t.Mismatches)
		w("- Rounds whose cuts left a gap: %d; the same boot id refused them without cutting: %d.", t.RoundsWithAGap, t.SameBootRefused)
		w("- Head after recovery equal to the first missing number minus one: %d. Most writes lost in one round: %d. Lines moved to side files: %d. Torn tails cut: %d.", t.ExpectedHeadAgrees, t.MaxSeqLost, t.LinesMoved, t.TornTailsCut)
		w("- A second start on the same boot changed nothing: %d. The next write took the next sequence number: %d.", t.Idempotent, t.WritesContinued)
	}
	if t := r.Trial6; t != nil {
		w("\n### Trial 6: across PID namespaces\n")
		if t.Unshare == "skipped" {
			w("Namespace creation skipped: %s.", t.Reason)
		} else {
			w("- Namespace made with %s. Writer namespace %s, client namespace %s. The writer wrote pid %d into writer.lock; the parent knows it as pid %d.", t.How, t.WriterPIDNS, t.ClientPIDNS, t.WriterPIDInItsNS, t.WriterPIDInParent)
			w("- %d writes through the socket, %d lost. Second writer ran: %s. Client refused to signal the writer: %s. Writer replaced after a kill from the parent: %s.", t.Writes, t.Lost, yesno(t.SecondWriterRan), yesno(t.ClientSignalRefused), yesno(t.ReplacedAfterKill))
			w("- The client says: %s", t.ClientNotice)
		}
	}
	if len(r.Violations) == 0 {
		w("\nViolations of a correctness invariant: none.")
	} else {
		for _, v := range r.Violations {
			w("\nVIOLATION: %s", v)
		}
	}
	return b.String()
}

func orDash(s string) string {
	if s == "" {
		return "n/a"
	}
	return s
}

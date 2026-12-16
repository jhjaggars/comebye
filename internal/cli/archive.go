package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/jhjaggars/comebye/internal/archive"
	"github.com/jhjaggars/comebye/internal/park"
)

// archive and recall work on this host's files and index; they do not need
// the Comebye server.

func archiveFlags(e *Env, fs *flag.FlagSet) *archive.Config {
	c := &archive.Config{}
	env := func(k string) string {
		if e.Getenv == nil {
			return ""
		}
		return e.Getenv(k)
	}
	fs.StringVar(&c.Encryption, "encryption", env("COMEBYE_ARCHIVE_ENCRYPTION"), "age (encrypt every segment; recipients required) or none (plaintext zstd, only where something else encrypts the copy); no default (COMEBYE_ARCHIVE_ENCRYPTION)")
	fs.StringVar(&c.Dir, "dir", env("COMEBYE_ARCHIVE_DIR"), "archive directory (COMEBYE_ARCHIVE_DIR)")
	fs.StringVar(&c.S3, "s3", env("COMEBYE_ARCHIVE_S3"), "archive bucket instead of a directory: https://HOST/BUCKET (COMEBYE_ARCHIVE_S3)")
	fs.StringVar(&c.S3Credentials, "s3-credentials", env("COMEBYE_ARCHIVE_S3_CREDENTIALS"), "mode-0600 file of key_id= and secret_key= lines (COMEBYE_ARCHIVE_S3_CREDENTIALS)")
	fs.StringVar(&c.S3Region, "s3-region", env("COMEBYE_ARCHIVE_S3_REGION"), "S3 region (default garage; COMEBYE_ARCHIVE_S3_REGION)")
	fs.BoolVar(&c.AdoptHost, "adopt-host", false, "write under a host name another machine claimed in the bucket")
	c.S3Plaintext = env("COMEBYE_ARCHIVE_S3_PLAINTEXT")
	fs.StringVar(&c.Recipient, "recipient", env("COMEBYE_ARCHIVE_RECIPIENT"), "recipients: post-quantum age1pq1... keys, or classic age1... and/or ssh-... keys (comma separated), or a file of them (COMEBYE_ARCHIVE_RECIPIENT)")
	fs.StringVar(&c.Identity, "identity", env("COMEBYE_ARCHIVE_IDENTITY"), "age identity file, needed to read the archive back (COMEBYE_ARCHIVE_IDENTITY)")
	fs.StringVar(&c.ClaudeDir, "claude-dir", env("COMEBYE_ARCHIVE_CLAUDE_DIR"), "Claude Code projects dir (default ~/.claude/projects)")
	fs.StringVar(&c.PiDir, "pi-dir", env("COMEBYE_ARCHIVE_PI_DIR"), "pi sessions dir (default ~/.pi/agent/sessions)")
	fs.StringVar(&c.OpencodeDir, "opencode-dir", env("COMEBYE_OPENCODE_MIRROR_DIR"), "where OpenCode sessions are mirrored as files (default ~/.local/state/comebye/opencode-sessions)")
	fs.StringVar(&c.Index, "index", env("COMEBYE_RECALL_INDEX"), "index file (default ~/.local/state/comebye/recall/index.db)")
	fs.StringVar(&c.Host, "host", env("COMEBYE_HOST_NAME"), "the host's name in archive keys (default this machine's short hostname; a worker's is NAME.INSTANCE_ID, shown by `comebye recall`)")
	return c
}

// archiveOpts are archive's flags (archiveSpec.flags binds them).
type archiveOpts struct {
	cfg                                        *archive.Config
	json, final, allHosts, noSource, ifChanged bool
	publish, pull, useGit, useGH, yes          bool
	gitEvery                                   time.Duration
	out, ledger, to, by, toDir, toRcpt, toEnc  string
}

func (o *archiveOpts) bind(e *Env, fs *flag.FlagSet) {
	fs.BoolVar(&o.json, "json", false, "machine-readable output")
	o.cfg = archiveFlags(e, fs)
	fs.StringVar(&o.out, "out", "", "keygen: directory to write identity.key and recipient.pub to (required)")
	fs.BoolVar(&o.final, "final", false, "run: the sessions have ended: also take each file's last, unterminated line now")
	fs.BoolVar(&o.allHosts, "all-hosts", false, "verify: check every host in the store (needs --no-source); index: index every host in the store, not only this one and the workers it uploaded")
	fs.BoolVar(&o.noSource, "no-source", false, "verify: check the store by itself: decode every segment and report gaps and overlaps, with no session files to compare")
	fs.BoolVar(&o.ifChanged, "if-changed", false, "index: for a frequent timer: do nothing unless the store or the ledger changed or the git check is due (needs --all-hosts)")
	fs.DurationVar(&o.gitEvery, "git-every", archive.DefaultGitEvery, "index --if-changed: how often to fetch and check commits against main; between checks, commits keep their verdict")
	fs.BoolVar(&o.publish, "publish", false, "index: removed: each host builds its own index")
	fs.BoolVar(&o.pull, "pull", false, "index: removed: each host builds its own index")
	fs.StringVar(&o.ledger, "ledger", "auto", "index: handoff links: FILE or - (the output of `comebye ledger --json --fields all --full --limit 0`), auto (run it), or none")
	fs.BoolVar(&o.useGit, "git", true, "index: check each commit against main in the local checkout (outcome source: git)")
	fs.BoolVar(&o.useGH, "gh", false, "index: refresh PR state with `gh` (network; sends repo branch names to GitHub; cached in the index)")
	fs.StringVar(&o.to, "to", "", "restore: directory to restore the session's files into (required)")
	fs.BoolVar(&o.yes, "yes", false, "delete: really delete (without it, only say what would be deleted)")
	fs.StringVar(&o.by, "by", "", "summary: who wrote the summary")
	fs.StringVar(&o.toDir, "to-dir", "", "rewrap: a new, empty archive directory to write the re-encrypted copy to (required)")
	fs.StringVar(&o.toRcpt, "to-recipient", "", "rewrap: the new recipients: age1pq1... keys, or age1... and/or ssh-... keys, or a file of them (with --to-encryption age)")
	fs.StringVar(&o.toEnc, "to-encryption", "age", "rewrap: the new archive's mode")
}

var archiveSpec = &cmdSpec{
	name:    "archive",
	summary: "keep every agent session forever: byte-exact, encrypted, append-only copies of Claude and pi session files, and an index to search them (`comebye recall` reads it); this host only",
	flags:   func(fs *flag.FlagSet) { new(archiveOpts).bind(&Env{}, fs) },
	common: []string{"json", "encryption", "dir", "s3", "s3-credentials", "s3-region", "adopt-host", "recipient", "identity",
		"claude-dir", "pi-dir", "opencode-dir", "index", "host"},
	enums: map[string]enum{"encryption": oneOf("age", "none"), "to-encryption": oneOf("age", "none")},
	placeholders: map[string]string{
		"out": "DIR", "ledger": "FILE|-|auto|none", "to": "DIR", "by": "NAME", "to-dir": "DIR", "to-recipient": "KEYS|FILE",
		"dir": "DIR", "s3": "URL", "s3-credentials": "FILE", "s3-region": "REGION", "recipient": "KEYS|FILE", "identity": "FILE",
		"claude-dir": "DIR", "pi-dir": "DIR", "opencode-dir": "DIR", "index": "FILE", "host": "NAME",
	},
	examples: []string{
		`comebye archive run --encryption age --dir /srv/archive --recipient recipient.pub`,
		`comebye archive status`,
		`comebye archive index --all-hosts --if-changed`,
	},
	verbs: []verbSpec{
		{name: "keygen", args: "--out DIR", summary: "make a post-quantum age identity and its recipient; keep the identity off the archiving host", flags: []string{"out"},
			examples: []string{`comebye archive keygen --out ~/archive-key`}},
		{name: "run", summary: "copy new session bytes into the archive", flags: []string{"final"},
			examples: []string{`comebye archive run`, `comebye archive run --final`}},
		{name: "verify", summary: "check the session files against their archive by sha256, or (--no-source) the store by itself", flags: []string{"all-hosts", "no-source"},
			examples: []string{`comebye archive verify --identity identity.key`, `comebye archive verify --no-source --all-hosts`}},
		{name: "status", summary: "this host's sessions, segments and sizes, and the index's freshness",
			examples: []string{`comebye archive status --json`}},
		{name: "index", summary: "build or refresh the recall index from the archive", flags: []string{"all-hosts", "if-changed", "git-every", "publish", "pull", "ledger", "git", "gh"},
			examples: []string{`comebye archive index`, `comebye archive index --all-hosts --if-changed --ledger none`}},
		{name: "restore", args: "SESSION --to DIR", summary: "write one session's files back, byte-exact", flags: []string{"to"},
			examples: []string{`comebye archive restore 1a2b3c4d --to /tmp/restored`}},
		{name: "delete", args: "SESSION", summary: "delete one session from the archive (tombstoned so it is not archived again)", flags: []string{"yes"},
			examples: []string{`comebye archive delete 1a2b3c4d`, `comebye archive delete 1a2b3c4d --yes`}},
		{name: "summary", args: "SESSION TEXT|-", summary: "attach a summary to a session", flags: []string{"by"},
			examples: []string{`comebye archive summary 1a2b3c4d "landed the gpg unlock" --by coordinator`}},
		{name: "rewrap", args: "--to-dir DIR", summary: "copy the archive to a new directory under new recipients or encryption", flags: []string{"to-dir", "to-recipient", "to-encryption"},
			examples: []string{`comebye archive rewrap --to-dir /srv/archive2 --to-recipient new.pub`}},
	},
}

func cmdArchive(e *Env, args []string) error {
	var o archiveOpts
	fs := flag.NewFlagSet("archive", flag.ContinueOnError)
	o.bind(e, fs)
	v, pos, err := parseVerb(e, archiveSpec, fs, args)
	if err != nil {
		return err
	}
	sub, asJSON, cfg := v.name, &o.json, o.cfg
	ledger, to, by, toDir, toRcpt, toEnc := &o.ledger, &o.to, &o.by, &o.toDir, &o.toRcpt, &o.toEnc
	yes, useGit, useGH, final, allHosts, noSource, publish, pull, ifChanged := &o.yes, &o.useGit, &o.useGH, &o.final, &o.allHosts, &o.noSource, &o.publish, &o.pull, &o.ifChanged
	gitEvery := &o.gitEvery
	if sub == "keygen" {
		out := &o.out
		if len(pos) > 0 || *out == "" {
			return usageErr("usage: comebye archive keygen --out DIR")
		}
		ident, rcpt, err := archive.GenerateIdentity()
		if err != nil {
			return err
		}
		if err := os.MkdirAll(*out, 0o700); err != nil {
			return err
		}
		idf, pubf := filepath.Join(*out, "identity.key"), filepath.Join(*out, "recipient.pub")
		if err := writeNew(idf, "# comebye archive identity (post-quantum age key, ML-KEM-768 + X25519; works with the age CLI 1.3 or later). Whoever holds this can read the archive: keep it off the archiving host.\n# created: "+time.Now().UTC().Format(time.RFC3339)+"\n# public key: "+rcpt+"\n"+ident+"\n", 0o600); err != nil {
			return err
		}
		if err := writeNew(pubf, rcpt+"\n", 0o644); err != nil {
			return err
		}
		if *asJSON {
			return jsonOut(e, map[string]any{"identity": idf, "recipient_file": pubf, "recipient": rcpt, "post_quantum": true})
		}
		fmt.Fprintf(e.Stdout, "post-quantum identity (secret): %s\nrecipient (public): %s\n%s\n", idf, pubf, rcpt)
		return nil
	}
	open := cfg.Open
	switch sub {
	case "verify", "status", "index", "restore", "rewrap":
		// These only read the store (rewrap writes to a new one with its
		// own sealer), so they need the identity, not recipients.
		open = cfg.OpenRead
	}
	a, err := open()
	if err != nil {
		return err
	}
	// A classic recipient is still accepted, with a note once per run: on
	// stderr here, and in verify's warnings (which verify prints itself).
	// rewrap writes under its own --to-recipient and warns about that.
	classic := cfg.RecipientWarning()
	if classic != "" && sub != "verify" && sub != "rewrap" {
		fmt.Fprintln(e.Stderr, "warning:", classic)
	}
	var classicWarns []string
	if classic != "" {
		classicWarns = []string{classic}
	}
	switch sub {
	case "run":
		if len(pos) > 0 {
			return usageErr("unexpected argument %q", pos[0])
		}
		t0 := time.Now()
		ship := a.Run
		if *final {
			ship = a.RunFinal
		}
		res, err := ship(cfg.Sources())
		if err != nil {
			return err
		}
		if *asJSON {
			return jsonOut(e, map[string]any{"result": res, "seconds": time.Since(t0).Seconds()})
		}
		fmt.Fprintf(e.Stdout, "%d files looked at, %d updated, %d segments written, %s copied, %s stored (%.1fs)\n",
			res.Files, res.Updated, res.Segments, human(res.RawBytes), human(res.StoredBytes), time.Since(t0).Seconds())
		if res.Tombstoned+res.Shrunk+res.Conflicts > 0 {
			fmt.Fprintf(e.Stdout, "skipped: %d deleted-on-request, %d smaller than archived, %d conflicts\n", res.Tombstoned, res.Shrunk, res.Conflicts)
		}
		for _, m := range res.Errors {
			fmt.Fprintln(e.Stderr, "error:", m)
		}
		if len(res.Errors) > 0 {
			return fmt.Errorf("%d files had errors", len(res.Errors))
		}
		return nil
	case "verify":
		if *allHosts && !*noSource {
			return usageErr("--all-hosts needs --no-source: other hosts' session files are not here to compare with")
		}
		o, err := cfg.OpenIdentity()
		if err != nil {
			return err
		}
		t0 := time.Now()
		if *noSource {
			c, err := a.VerifyStore(o, *allHosts)
			if err != nil {
				return err
			}
			if *asJSON {
				if jerr := jsonOut(e, map[string]any{"result": c, "seconds": time.Since(t0).Seconds(), "mode": a.S.Mode(), "warnings": append([]string{}, classicWarns...)}); jerr != nil {
					return jerr
				}
			} else {
				for _, w := range classicWarns {
					fmt.Fprintln(e.Stderr, "warning:", w)
				}
				fmt.Fprintf(e.Stdout, "%d hosts %v: %d streams, %d segments, %s raw; %d bad, %d gaps, %d overlaps, %d misnamed (%.1fs)\n",
					len(c.Hosts), c.Hosts, c.Streams, c.Segments, human(c.Bytes), c.Bad, c.Gaps, c.Overlaps, c.Unnamed, time.Since(t0).Seconds())
				for _, f := range c.Failures {
					fmt.Fprintln(e.Stderr, "fault:", f)
				}
			}
			if !c.OK() {
				return fmt.Errorf("the store has %d faults", c.Bad+c.Gaps+c.Overlaps+c.Unnamed)
			}
			return nil
		}
		vr, err := a.Verify(o, cfg.Sources())
		if err != nil {
			return err
		}
		warns := append(archive.CheckPerms(a.Dir(), filepath.Dir(cfg.IndexPath()), cfg.IndexPath()), classicWarns...)
		if *asJSON {
			return jsonOut(e, map[string]any{"result": vr, "seconds": time.Since(t0).Seconds(), "mode": a.S.Mode(), "warnings": warns})
		}
		for _, w := range warns {
			fmt.Fprintln(e.Stderr, "warning:", w)
		}
		if a.S.Mode() == archive.ModeNone {
			fmt.Fprintln(e.Stderr, "note: this archive is plaintext; keep it, and every copy of it, only where the copy is encrypted by something else")
		}
		fmt.Fprintf(e.Stdout, "%d files: %d match their archive by sha256 (%s compared; %d have newer bytes not yet archived), %d not archived, %d differ (%.1fs)\n",
			vr.Files, vr.Matched, human(vr.Bytes), vr.Behind, vr.Missing, vr.Mismatched, time.Since(t0).Seconds())
		for _, f := range vr.Failures {
			fmt.Fprintln(e.Stderr, "mismatch:", f)
		}
		if vr.Mismatched > 0 {
			return fmt.Errorf("%d files differ from their archive", vr.Mismatched)
		}
		return nil
	case "status":
		ss, err := a.Sessions()
		if err != nil {
			return err
		}
		var raw, segs, stored int64
		byKind := map[string]int{}
		for _, s := range ss {
			raw += s.Bytes
			segs += int64(s.Segments)
			byKind[s.Kind]++
		}
		if sz, ok := a.B.(interface{ Size(string) (int64, error) }); ok {
			keys, err := a.B.List("v1/" + a.Host + "/")
			if err != nil {
				return err
			}
			for _, k := range keys {
				if n, err := sz.Size(k); err == nil {
					stored += n
				}
			}
		}
		ix, err := archive.NewReader(cfg.IndexPath()).Status(context.Background())
		if err != nil {
			return err
		}
		if *asJSON {
			return jsonOut(e, map[string]any{"host": a.Host, "sessions": len(ss), "by_kind": byKind, "segments": segs, "raw_bytes": raw, "stored_bytes": stored, "index": ix})
		}
		ratio := 0.0
		if stored > 0 {
			ratio = float64(raw) / float64(stored)
		}
		fmt.Fprintf(e.Stdout, "host %s: %d sessions %v, %d segments, %s raw, %s stored (%.1fx)\n", a.Host, len(ss), byKind, segs, human(raw), human(stored), ratio)
		printIndexFreshness(e, cfg.IndexPath(), ix)
		return nil
	case "index":
		if *publish || *pull {
			return usageErr("--publish and --pull are gone: each host now builds its own index with `archive index --all-hosts --if-changed`; see docs/archive.md")
		}
		if *ifChanged && !*allHosts {
			return usageErr("--if-changed needs --all-hosts: it looks at the whole store")
		}
		o, err := cfg.OpenIdentity()
		if err != nil {
			return err
		}
		var links []archive.Link
		ledgerOK := true
		switch *ledger {
		case "none":
		case "auto":
			exe, _ := os.Executable()
			var b bytes.Buffer
			// Every handoff with every field whole: the index keeps briefs.
			cmd := exec.Command(exe, "ledger", "--json", "--fields", "all", "--full", "--limit", "0")
			cmd.Stdout = &b
			if err := cmd.Run(); err != nil {
				ledgerOK = false
				fmt.Fprintln(e.Stderr, "note: could not read the ledger (", err, "); indexing without handoff links")
			} else if links, err = archive.LoadLinks(&b); err != nil {
				ledgerOK = false
				fmt.Fprintln(e.Stderr, "note: bad ledger output:", err)
			}
		default:
			var r io.Reader = e.Stdin
			if *ledger != "-" {
				f, err := os.Open(*ledger)
				if err != nil {
					return err
				}
				defer f.Close()
				r = f
			}
			if links, err = archive.LoadLinks(r); err != nil {
				return err
			}
		}
		ix := &archive.Index{Path: cfg.IndexPath()}
		t0 := time.Now()
		if *ifChanged {
			res, err := ix.SyncIfChanged(a, o, links, archive.GateOptions{Git: *useGit, GH: *useGH, LedgerOK: ledgerOK, GitEvery: *gitEvery})
			if *asJSON {
				if jerr := jsonOut(e, map[string]any{"result": res, "index": ix.Path, "links": len(links), "seconds": time.Since(t0).Seconds()}); jerr != nil {
					return jerr
				}
				return err
			}
			if res.Ran {
				st := res.Stats
				fmt.Fprintf(e.Stdout, "%d sessions in %d threads: %d indexed (%d messages), %d unchanged, %d removed; git pass: %v, optimized: %v; %s (%.1fs)\n",
					st.Sessions, st.Threads, st.Indexed, st.Messages, st.Unchanged, st.Removed, res.GitPass, res.Optimized, ix.Path, time.Since(t0).Seconds())
				for _, m := range st.Errors {
					fmt.Fprintln(e.Stderr, "error:", m)
				}
			} else if err == nil {
				fmt.Fprintf(e.Stdout, "nothing changed; %s (%.1fs)\n", ix.Path, time.Since(t0).Seconds())
			}
			return err
		}
		st, err := ix.Sync(a, o, links, archive.SyncOptions{Git: *useGit, GH: *useGH, AllHosts: *allHosts})
		if err != nil {
			return err
		}
		if *asJSON {
			return jsonOut(e, map[string]any{"result": st, "index": ix.Path, "links": len(links), "seconds": time.Since(t0).Seconds()})
		}
		fmt.Fprintf(e.Stdout, "%d sessions in %d threads: %d indexed (%d messages), %d unchanged, %d removed; %d handoff links read; %s (%.1fs)\n",
			st.Sessions, st.Threads, st.Indexed, st.Messages, st.Unchanged, st.Removed, len(links), ix.Path, time.Since(t0).Seconds())
		if *allHosts {
			fmt.Fprintf(e.Stdout, "hosts: %s\n", strings.Join(st.Hosts, ", "))
		}
		for _, m := range st.Errors {
			fmt.Fprintln(e.Stderr, "error:", m)
		}
		return nil
	case "rewrap":
		if len(pos) > 0 || *toDir == "" {
			return usageErr("usage: comebye archive rewrap --to-dir DIR [--to-encryption age --to-recipient KEYS | --to-encryption none] (needs --identity when the current archive is age)")
		}
		o, err := cfg.OpenIdentity()
		if err != nil {
			return err
		}
		var ns archive.Sealer
		switch *toEnc {
		case archive.ModeAge:
			if *toRcpt == "" {
				return usageErr("--to-encryption age needs --to-recipient")
			}
			if ns, err = archive.NewSealer(*toRcpt); err != nil {
				return err
			}
			if r, err := archive.ParseRecipients(*toRcpt); err == nil {
				if w := archive.ClassicWarning(r); w != "" {
					fmt.Fprintln(e.Stderr, "warning: the new archive:", w)
				}
			}
		case archive.ModeNone:
			if *toRcpt != "" {
				return usageErr("--to-recipient makes no sense with --to-encryption none")
			}
			ns = archive.NoneSealer{}
			fmt.Fprintln(e.Stderr, "note: the new archive will be plaintext; keep it, and every copy of it, only where the copy is encrypted by something else")
		default:
			return usageErr("--to-encryption must be age or none")
		}
		dst, err := archive.NewFSBackend(*toDir)
		if err != nil {
			return err
		}
		if err := archive.EnsureMode(dst, ns.Mode()); err != nil {
			return err
		}
		t0 := time.Now()
		st, err := a.Rewrap(o, dst, ns)
		if err != nil {
			return err
		}
		fmt.Fprintf(e.Stdout, "rewrapped (%s to %s) into %s: %d segments, %d notes, %d tombstones (%d already there) in %.1fs. The source is unchanged; run `archive verify` against the new directory before retiring the old one.\n",
			a.S.Mode(), ns.Mode(), *toDir, st.Segments, st.Notes, st.Tombstones, st.Skipped, time.Since(t0).Seconds())
		return nil
	case "restore":
		if len(pos) != 1 || *to == "" {
			return usageErr("usage: comebye archive restore SESSION --to DIR [--host HOST]")
		}
		o, err := cfg.OpenIdentity()
		if err != nil {
			return err
		}
		ref, err := a.FindSession(pos[0])
		if err != nil {
			return err
		}
		var total int64
		for _, s := range ref.Streams {
			dst := filepath.Join(*to, filepath.FromSlash(s))
			if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
				return err
			}
			f, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
			if err != nil {
				return err
			}
			n, err := archive.StreamTo(f, a.B, o, a.Host, ref.Kind, s)
			f.Close()
			if err != nil {
				return err
			}
			total += n
		}
		fmt.Fprintf(e.Stdout, "restored %s %s: %d files, %s, into %s\n", ref.Kind, ref.SID, len(ref.Streams), human(total), *to)
		return nil
	case "delete":
		if len(pos) != 1 {
			return usageErr("usage: comebye archive delete SESSION [--yes] [--host HOST]")
		}
		ref, err := a.FindSession(pos[0])
		if err != nil {
			return err
		}
		if !*yes {
			fmt.Fprintf(e.Stdout, "would delete %s %s: %d files, %d segments, %s raw. The source files are not touched. Run again with --yes.\n", ref.Kind, ref.SID, len(ref.Streams), ref.Segments, human(ref.Bytes))
			return nil
		}
		n, err := a.DeleteSession(ref.Kind, ref.Slug, ref.SID)
		if err != nil {
			return err
		}
		if _, err := os.Stat(cfg.IndexPath()); err == nil {
			if err := (&archive.Index{Path: cfg.IndexPath()}).DeleteSession(a.Host, ref.Kind, ref.SID); err != nil {
				return err
			}
		}
		fmt.Fprintf(e.Stdout, "deleted %s %s: %d segments, and its index rows. A tombstone keeps it from being archived again while the source files exist.\n", ref.Kind, ref.SID, n)
		return nil
	case "summary":
		if len(pos) != 2 {
			return usageErr("usage: comebye archive summary SESSION TEXT|- [--host HOST]")
		}
		ref, err := a.FindSession(pos[0])
		if err != nil {
			return err
		}
		text := pos[1]
		if text == "-" {
			b, err := io.ReadAll(e.Stdin)
			if err != nil {
				return err
			}
			text = string(b)
		}
		text = strings.TrimSpace(text)
		if text == "" {
			return usageErr("empty summary")
		}
		if err := a.SetSummary(ref.Kind, ref.SID, text, *by); err != nil {
			return err
		}
		fmt.Fprintf(e.Stdout, "summary stored for %s %s (shown after the next `comebye archive index`)\n", ref.Kind, ref.SID)
		return nil
	}
	return nil
}

// printIndexFreshness says what the index file holds and how old it is.
func printIndexFreshness(e *Env, path string, st archive.IndexStatus) {
	switch st.State {
	case "missing":
		fmt.Fprintf(e.Stdout, "index: none at %s\n", path)
	case "outdated":
		fmt.Fprintf(e.Stdout, "index: %s is in an older format\n", path)
	case "unavailable":
		fmt.Fprintf(e.Stdout, "index: %s could not be read\n", path)
	default:
		ago := func(at string) string {
			if t, err := time.Parse(time.RFC3339, at); err == nil {
				return time.Since(t).Round(time.Minute).String() + " ago"
			}
			return "at an unknown time"
		}
		age := "built " + ago(st.BuiltAt)
		if st.CheckedAt != "" {
			age += ", last checked " + ago(st.CheckedAt)
		}
		if st.State == "stale" {
			age += " (stale)"
		}
		fmt.Fprintf(e.Stdout, "index: %s; %d sessions on %s\n", age, st.Sessions, strings.Join(st.Hosts, ", "))
	}
}

func writeNew(path, content string, mode os.FileMode) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	if _, err := f.WriteString(content); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

func human(n int64) string {
	f := float64(n)
	for _, u := range []string{"B", "KB", "MB", "GB", "TB"} {
		if f < 1024 || u == "TB" {
			if u == "B" {
				return fmt.Sprintf("%d B", n)
			}
			return fmt.Sprintf("%.1f %s", f, u)
		}
		f /= 1024
	}
	return ""
}

// recallOpts are recall's flags (recallSpec.flags binds them).
type recallOpts struct {
	json, local bool
	index       string
	login       string
	f           archive.Filter
	text        int
	// out: the lists' --fields and --full; --limit is the index's own
	// (f.Limit), sent with the query.
	out outOpts
}

func (o *recallOpts) bind(fs *flag.FlagSet) {
	fs.BoolVar(&o.json, "json", false, "machine-readable output")
	fs.StringVar(&o.index, "index", "", "read this index file instead of asking the hub (default: $COMEBYE_RECALL_INDEX when set)")
	fs.BoolVar(&o.local, "local", false, "read this host's own index (~/.local/state/comebye/recall/index.db) instead of asking the hub")
	fs.StringVar(&o.login, "login", "", "asking the hub: "+readLoginUsage)
	fs.StringVar(&o.f.Since, "since", "", "sessions active on or after this date (2026-10-01)")
	fs.StringVar(&o.f.Until, "until", "", "sessions started before this date (2026-11-01)")
	fs.StringVar(&o.f.Host, "host", "", "only this host, by its exact name; a worker's bare name finds every VM that had it")
	fs.StringVar(&o.f.Kind, "kind", "", "only this agent kind (claude, pi)")
	fs.StringVar(&o.f.Project, "project", "", "repo, directory, branch or title contains this")
	fs.StringVar(&o.f.Branch, "branch", "", "exactly this branch (the session's or its handoff's)")
	fs.StringVar(&o.f.Ledger, "ledger", "", "a handoff id")
	fs.IntVar(&o.f.Limit, "limit", 0, "most rows (default 30; search 15)")
	fs.IntVar(&o.text, "text", 0, "show: also print the first N indexed messages")
	fs.StringVar(&o.out.fields, "fields", "", "with --json: the item fields to print, comma-separated, or all (default: the list's own few, named under Fields)")
	fs.BoolVar(&o.out.full, "full", false, fmt.Sprintf("do not cut long text (JSON strings over %d characters, table cells over %d)", cutChars, cellChars))
}

var recallFilters = []string{"since", "until", "host", "kind", "project", "branch", "ledger", "limit", "fields", "full"}

// The recall lists. Their --limit is the index's (sent with the query), so
// the total is what came back.
var (
	recallThreads = &listSpec{
		cmd:      "recall threads",
		noun:     "threads",
		defaults: []string{"id", "title", "verdict", "outcome", "started", "ended"},
		fields:   []string{"id", "title", "verdict", "outcome", "started", "ended", "brief", "hosts", "repos", "branches", "keywords", "summary", "outcomes", "sessions", "score"},
		newest:   true,
		ownLimit: true,
		next:     []string{"`comebye recall show THREAD` prints a thread's outcomes and sessions"},
	}
	recallSessions = &listSpec{
		cmd:      "recall list",
		noun:     "sessions",
		defaults: []string{"id", "host", "kind", "repo", "branch", "started", "title"},
		fields: []string{"id", "host", "kind", "repo", "branch", "started", "title", "ended", "n_msgs", "n_sub", "ledger_id", "plan_id",
			"ref", "summary", "first_prompt", "snippet", "role", "seq"},
		newest:   true,
		ownLimit: true,
		next:     []string{"`comebye recall show SESSION --text 20` prints a session and its first messages"},
	}
	recallProduced = &listSpec{
		cmd:      "recall produced",
		noun:     "artifacts",
		defaults: []string{"type", "ref", "session", "verdict"},
		fields:   []string{"type", "ref", "session", "verdict", "url", "repo", "branch", "title", "rel", "detail", "seq", "sub", "ts", "patch_id", "pr"},
		ownLimit: true,
		next:     []string{"`comebye recall show SESSION` prints the session that made it"},
	}
)

// recallSearched says what a recall list searched, for its "0 …" line:
// the words and the filters.
func recallSearched(sub string, pos []string, f archive.Filter) string {
	var w []string
	switch sub {
	case "ask", "search":
		w = append(w, fmt.Sprintf("match %q", strings.Join(pos, " ")))
	case "todo":
		w = append(w, "ended without landing")
	case "commit":
		w = append(w, "are behind commit "+strings.Join(pos, " "))
	case "produced":
		w = append(w, "match "+strings.Join(pos, " "))
	default:
		w = append(w, "are in the index")
	}
	for _, kv := range [][2]string{{"since", f.Since}, {"until", f.Until}, {"host", f.Host}, {"kind", f.Kind}, {"project", f.Project}, {"branch", f.Branch}, {"ledger", f.Ledger}} {
		if kv[1] != "" {
			w = append(w, "--"+kv[0]+" "+kv[1])
		}
	}
	return strings.Join(w, " ")
}

// filtered says whether any filter narrows a recall query.
func filtered(f archive.Filter) bool {
	return f.Since != "" || f.Until != "" || f.Host != "" || f.Kind != "" || f.Project != "" || f.Branch != "" || f.Ledger != ""
}

var recallSpec = &cmdSpec{
	name:         "recall",
	summary:      "answer \"we worked on something like this once, what was the outcome?\": finds the piece of work and shows how it ended (commits on main, PRs, report, deploy), its sessions, and the conversation behind a commit",
	flags:        func(fs *flag.FlagSet) { new(recallOpts).bind(fs) },
	common:       []string{"json", "index", "local", "login"},
	enums:        map[string]enum{"kind": oneOf(park.Kinds...)},
	placeholders: map[string]string{"since": "DATE", "until": "DATE", "index": "FILE", "ledger": "ID", "text": "N", "limit": "N", "login": "LOGIN"},
	examples: []string{
		`comebye recall ask "the steward that posted PR comments twice"`,
		`comebye recall search spot price --since 2026-11-01 --login you@example.com`,
		`comebye recall commit 69a1ce6`,
	},
	verbs: []verbSpec{
		{name: "ask", args: "QUESTION", summary: "the pieces of work that match what you remember, with how each ended", flags: recallFilters, list: recallThreads,
			examples: []string{`comebye recall ask "gpg unlock with a passkey"`, `comebye recall ask "spot prices" --project comebye --limit 5`}},
		{name: "threads", summary: "the pieces of work (threads), newest first", flags: recallFilters, list: recallThreads,
			examples: []string{`comebye recall threads --since 2026-11-20`}},
		{name: "todo", summary: "threads that ended without landing: work that may still be owed", flags: recallFilters, list: recallThreads,
			examples: []string{`comebye recall todo --project comebye`}},
		{name: "list", summary: "the sessions, newest first", flags: recallFilters, list: recallSessions,
			examples: []string{`comebye recall list --host myhost --kind pi`}},
		{name: "search", args: "WORDS...", summary: "sessions whose messages contain the words", flags: recallFilters, list: recallSessions,
			examples: []string{`comebye recall search conformance test`, `comebye recall search "front door" --branch main --json`}},
		{name: "show", args: "THREAD|SESSION", summary: "one thread (its outcomes and sessions) or one session (its commits, what it produced and, with --text, its messages)", flags: []string{"text"},
			examples: []string{`comebye recall show t-8c8978bb`, `comebye recall show 1a2b3c4d --text 20`}},
		{name: "commit", args: "SHA", summary: "the sessions behind a commit", flags: []string{"fields", "full"}, list: recallSessions,
			examples: []string{`comebye recall commit ba3dfc2`}},
		{name: "produced", args: "REF", summary: "the session that produced an artifact: a commit SHA, pg_ id, owner/repo#N, owner/repo@tag, GitHub URL or sha256: digest", flags: recallFilters, list: recallProduced,
			examples: []string{`comebye recall produced pg_0123456789`, `comebye recall produced jhjaggars/comebye#145`}},
	},
}

func cmdRecall(e *Env, args []string) error {
	var o recallOpts
	fs := flag.NewFlagSet("recall", flag.ContinueOnError)
	o.bind(fs)
	verb, pos, err := parseVerb(e, recallSpec, fs, args)
	if err != nil {
		return err
	}
	sub := verb.name
	if o.index == "" && e.Getenv != nil {
		o.index = e.Getenv("COMEBYE_RECALL_INDEX")
	}
	switch sub {
	case "ask", "search":
		if len(pos) == 0 {
			return usageErr("%s", map[string]string{"ask": "usage: comebye recall ask \"what you remember about it\" [filters]", "search": "usage: comebye recall search WORDS... [filters]"}[sub])
		}
	case "commit":
		if len(pos) != 1 {
			return usageErr("usage: comebye recall commit SHA")
		}
	case "produced":
		if len(pos) != 1 {
			return usageErr("usage: comebye recall produced REF  (a commit SHA, pg_ id, owner/repo#N, owner/repo@tag, GitHub URL or sha256: digest)")
		}
	case "show":
		if len(pos) != 1 {
			return usageErr("usage: comebye recall show THREAD|SESSION [--text N]")
		}
	}
	q := archive.RecallQuery{Op: sub, Args: pos, Filter: o.f, Text: o.text}
	var a *archive.RecallAnswer
	if o.index != "" || o.local {
		// A local index, by choice.
		path := o.index
		if path == "" {
			path = archive.Config{}.IndexPath()
		}
		if _, err := os.Stat(path); err != nil {
			return fmt.Errorf("no index at %s: run `comebye archive index` first", path)
		}
		ix := &archive.Index{Path: path}
		if ix.Outdated() {
			return fmt.Errorf("the index at %s is in an older format: run `comebye archive index` to rebuild it", path)
		}
		if a, err = ix.Recall(q); err != nil {
			return err
		}
	} else {
		// The hub's index, through this host's server.
		c, err := newClient(e)
		if err != nil {
			return err
		}
		c.readAs(e, o.login)
		defer c.workSideNote(e)
		a = &archive.RecallAnswer{}
		if err := c.call("POST", "/api/recall/query", nil, q, a); err != nil {
			var ae *apiError
			if errors.As(err, &ae) && ae.code == "no_index" {
				return fmt.Errorf("the hub has no transcript index yet (it builds one hourly; --index FILE or --local reads a local one)")
			}
			return err
		}
	}
	return printRecall(e, sub, &o, pos, a)
}

// recallList prints one of recall's lists through emitList: the total,
// whether the index's --limit cut it, and what was searched when empty.
func recallList[T any](e *Env, o *recallOpts, ls *listSpec, sub string, pos []string, items []T, each func(i int, it T)) error {
	out := o.out
	out.asJSON, out.limit = o.json, 0
	if err := out.check(); err != nil {
		return err
	}
	l := listOut[T]{items: items, searched: recallSearched(sub, pos, o.f)}
	lim := o.f.Limit
	if lim == 0 {
		lim = map[string]int{"search": 15, "list": 30, "threads": 30, "todo": 30}[sub]
	}
	cut := ""
	if lim > 0 && len(items) >= lim {
		cut = fmt.Sprintf("the index stops at --limit %d; --limit %d finds more", lim, lim*4)
		l.help = []string{cut}
	}
	switch {
	case filtered(o.f):
		l.hints = []string{"without --since, --until, --host, --kind, --project, --branch and --ledger it looks through every session"}
	case sub == "search":
		l.hints = []string{"`comebye recall ask \"what you remember\"` finds work by what it was about"}
	}
	return emitList(e, &out, ls, l, func(items []T, total string) error {
		for i, it := range items {
			each(i, it)
		}
		if cut != "" {
			total += " (" + cut + ")"
		}
		fmt.Fprintln(e.Stdout, total)
		return nil
	})
}

// printRecall prints one recall answer.
func printRecall(e *Env, sub string, o *recallOpts, pos []string, a *archive.RecallAnswer) error {
	asJSON := o.json
	switch sub {
	case "ask", "threads", "todo":
		return recallList(e, o, recallThreads, sub, pos, a.Threads, func(i int, v archive.ThreadView) {
			printThread(e, i+1, v, sub == "ask")
		})
	case "list", "search", "commit":
		return recallList(e, o, recallSessions, sub, pos, a.Rows, func(_ int, r map[string]any) {
			printSession(e, r)
		})
	case "produced":
		if !a.Known {
			return usageErr("that is not an artifact reference: give a commit SHA (7+ hex), a pg_ id, owner/repo#N, owner/repo@tag, a GitHub URL or a sha256: digest")
		}
		return recallList(e, o, recallProduced, sub, pos, a.Items, func(_ int, it archive.ProducedItem) {
			printProduced(e, it, true)
		})
	case "show":
		if v := a.Thread; v != nil {
			if asJSON {
				return jsonOut(e, v)
			}
			printThread(e, 0, *v, true)
			fmt.Fprintf(e.Stdout, "    keywords: %s\n", v.Keywords)
			for _, o := range v.Outcomes {
				fmt.Fprintf(e.Stdout, "    %-18s %s  (%s)\n", o.Kind, oneLine(o.Text, 160), o.Source)
			}
			for _, sv := range v.Sessions {
				fmt.Fprintf(e.Stdout, "    session %s %-6s %s  %s  %s\n", shortID(sv.Kind, sv.ID), sv.Kind, sv.Host, strings.Replace(sv.Started[:min(16, len(sv.Started))], "T", " ", 1), oneLine(sv.Title, 70))
			}
			return nil
		}
		s := a.Session
		if asJSON {
			return jsonOut(e, map[string]any{"session": s, "commits": a.Commits, "messages": a.Messages})
		}
		printSession(e, s)
		if t := a.ThreadOf; t != "" {
			fmt.Fprintf(e.Stdout, "    thread       %s  (comebye recall show %s)\n", t, t)
		}
		for _, k := range []string{"cwd", "first_prompt", "brief", "summary", "plan_id", "ref", "ledger_agent", "version"} {
			if v := str(s[k]); v != "" {
				fmt.Fprintf(e.Stdout, "    %-12s %s\n", k, v)
			}
		}
		fmt.Fprintf(e.Stdout, "    %-12s %v messages, %v from subagents, %v bytes archived in %v files\n", "size", str(s["n_msgs"]), str(s["n_sub"]), str(s["n_bytes"]), str(s["n_streams"]))
		for _, it := range a.Produced {
			if it.Type == "commit" && it.Rel == "seen" {
				continue
			}
			printProduced(e, it, false)
		}
		for _, m := range a.Messages {
			who := str(m["role"])
			if str(m["sub"]) != "" {
				who += "(sub " + str(m["sub"]) + ")"
			}
			fmt.Fprintf(e.Stdout, "  [%s] %s: %s\n", str(m["seq"]), who, oneLine(str(m["text"]), 300))
		}
		return nil
	}
	return nil
}

// printProduced prints one artifact: with its session when it answers a lookup,
// and without it in a session's own list.
func printProduced(e *Env, it archive.ProducedItem, withSession bool) {
	ref := it.Ref
	if it.Type == "commit" {
		ref = ref[:min(8, len(ref))]
	}
	line := fmt.Sprintf("    %-7s %s", it.Type, ref)
	if it.Type == "commit" {
		line += " " + it.Rel
		if it.Verdict != "" {
			line += ", " + it.Verdict
			if it.LandedAs != "" {
				line += " as " + it.LandedAs
			}
			if it.How != "" {
				line += " by " + it.How
			}
		}
		if it.PR != "" {
			line += ", " + it.PR
		}
	}
	if it.Detail != "" && it.Type != "commit" {
		line += " (" + it.Detail + ")"
	}
	if it.Title != "" {
		line += "  " + oneLine(it.Title, 80)
	}
	line += fmt.Sprintf("  [turn %d]", it.Seq)
	if !withSession {
		fmt.Fprintln(e.Stdout, line)
		return
	}
	m := it.Session
	fmt.Fprintf(e.Stdout, "%s  %s  %s  %s\n%s\n", strings.Replace(m.Started[:min(16, len(m.Started))], "T", " ", 1), m.Kind, shortID(m.Kind, m.ID), m.Host, line)
}

func str(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case float64:
		return fmt.Sprintf("%.0f", x)
	case string:
		return x
	}
	return fmt.Sprint(v)
}

func oneLine(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > n {
		s = s[:n] + "…"
	}
	return s
}

func shortID(kind, id string) string {
	if kind == "pi" || kind == "opencode" || kind == "goose" || kind == "openclaw" {
		if _, after, ok := strings.Cut(id, "_"); ok {
			id = after
		}
	}
	if len(id) > 8 {
		id = id[:8]
	}
	return id
}

func printSession(e *Env, r map[string]any) {
	when := str(r["started"])
	if len(when) >= 16 {
		when = strings.Replace(when[:16], "T", " ", 1)
	}
	where := str(r["repo"])
	if b := str(r["branch"]); b != "" {
		where += "@" + b
	}
	title := str(r["title"])
	if title == "" {
		title = oneLine(str(r["first_prompt"]), 70)
	}
	extra := ""
	if v := str(r["ledger_id"]); v != "" {
		extra += " [handoff " + v + "]"
	}
	if v := str(r["ref"]); v != "" {
		extra += " [" + v + "]"
	}
	fmt.Fprintf(e.Stdout, "%s  %-6s %s  %s  %s  %s%s\n", when, str(r["kind"]), shortID(str(r["kind"]), str(r["id"])), str(r["host"]), where, oneLine(title, 80), extra)
	if sn := str(r["snippet"]); sn != "" {
		fmt.Fprintf(e.Stdout, "    %s: %s\n", str(r["role"]), oneLine(sn, 200))
	}
	if sm := str(r["summary"]); sm != "" && str(r["snippet"]) == "" {
		fmt.Fprintf(e.Stdout, "    summary: %s\n", oneLine(sm, 200))
	}
	if sh := str(r["sha"]); sh != "" {
		fmt.Fprintf(e.Stdout, "    commit %s (%s) %s\n", sh[:min(8, len(sh))], str(r["rel"]), str(r["subject"]))
	}
}

var _ = json.Marshal

var verdictLabel = map[string]string{
	"landed": "LANDED", "open": "OPEN", "unlanded": "NOT LANDED", "abandoned": "ABANDONED", "failed": "FAILED", "unknown": "OUTCOME UNKNOWN", "reported": "REPORTED (no code)",
}

// printThread is the short answer: what it was, when, how it ended, and
// where to dig in. Every outcome line names its source.
func printThread(e *Env, n int, v archive.ThreadView, detail bool) {
	day := func(s string) string { return s[:min(10, len(s))] }
	num := ""
	if n > 0 {
		num = fmt.Sprintf("%d. ", n)
	}
	fmt.Fprintf(e.Stdout, "%s%s  [%s]  %s\n", num, oneLine(v.Title, 100), v.ID, verdictLabel[v.Verdict])
	where := v.Repos
	if v.Branches != "" {
		where += " @ " + v.Branches
	}
	fmt.Fprintf(e.Stdout, "    %s to %s, %d sessions on %s, %s\n", day(v.Started), day(v.Ended), len(v.Sessions), v.Hosts, oneLine(where, 90))
	fmt.Fprintf(e.Stdout, "    outcome: %s\n", v.Outcome)
	if !detail {
		return
	}
	var commits, prs, docs, decisions, reports []string
	srcs := map[string]bool{}
	for _, o := range v.Outcomes {
		switch {
		case strings.HasPrefix(o.Kind, "commit-"):
			st := strings.TrimPrefix(o.Kind, "commit-")
			if st == "landed" {
				st = "on main"
			}
			commits = append(commits, fmt.Sprintf("%s [%s]", oneLine(o.Text, 70), st))
			srcs["git"] = true
		case strings.HasPrefix(o.Kind, "pr-"):
			prs = append(prs, oneLine(o.Text, 80))
			srcs["gh"] = true
		case o.Kind == "doc":
			docs = append(docs, o.Text)
		case o.Kind == "decision":
			decisions = append(decisions, oneLine(o.Text, 160))
		case o.Kind == "last-message":
			reports = append(reports, "ended with: "+oneLine(o.Text, 220)+" ("+o.Source+")")
		case o.Kind == "report":
			reports = append(reports, oneLine(o.Text, 220)+" ("+o.Source+")")
		case o.Kind == "handoff" || o.Kind == "unmerged" || o.Kind == "abandoned":
			srcs["ledger"] = true
		}
	}
	for _, r := range reports[:min(1, len(reports))] {
		fmt.Fprintf(e.Stdout, "    report: %s\n", r)
	}
	if v.Summary != "" {
		fmt.Fprintf(e.Stdout, "    summary: %s\n", oneLine(v.Summary, 260))
	}
	for _, d := range decisions[:min(2, len(decisions))] {
		fmt.Fprintf(e.Stdout, "    decision (user's words, heuristic): %s\n", d)
	}
	for _, l := range []struct {
		name string
		v    []string
	}{{"commits", commits}, {"PRs", prs}, {"docs", docs}} {
		if len(l.v) > 0 {
			shown := l.v[:min(4, len(l.v))]
			more := ""
			if len(l.v) > 4 {
				more = fmt.Sprintf(" (+%d more)", len(l.v)-4)
			}
			fmt.Fprintf(e.Stdout, "    %s: %s%s\n", l.name, strings.Join(shown, "; "), more)
		}
	}
	var ids []string
	for _, sv := range v.Sessions[:min(6, len(v.Sessions))] {
		ids = append(ids, shortID(sv.Kind, sv.ID))
	}
	fmt.Fprintf(e.Stdout, "    sessions: %s -> comebye recall show %s\n", strings.Join(ids, " "), v.ID)
}

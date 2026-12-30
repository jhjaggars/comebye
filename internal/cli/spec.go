package cli

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"slices"
	"sort"
	"strings"
)

// A cmdSpec describes one command for help, usage errors and the
// conformance test (conformance_test.go): its verbs, its flags and how to
// use it. The command's own code binds the same flags (flags), so the help
// is rendered from the FlagSet the command parses and cannot drift from it.
type cmdSpec struct {
	name, summary string
	// verbs are the command's subcommands; a verb's name may be two words
	// ("set create").
	verbs []verbSpec
	// defaultVerb is the verb a line with none runs (archived: list);
	// empty, a verb is required.
	defaultVerb string
	// bareHelp: the command alone prints its help (exit 0) instead of
	// asking for a verb (api, steward).
	bareHelp bool
	// flags defines every flag the command takes on fs.
	flags func(fs *flag.FlagSet)
	// common names the flags every verb takes (e.g. "json").
	common   []string
	examples []string
	// schema describes an input the command reads (e.g. a JSON file).
	schema string
	// args are a verbless command's arguments, for its usage line
	// ("AGENT TEXT|-", "--host H --brief FILE|-"). A spec with no verbs is
	// verbless: every flag is the command's own.
	args string
	// enums are the flags whose value is one of a fixed set: an unknown
	// value is a usage error that lists the valid ones, and the help shows
	// them as the flag's placeholder.
	enums map[string]enum
	// placeholders name a flag's value in the help where its type says too
	// little ("FILE|-" instead of STRING).
	placeholders map[string]string
	// list: a verbless command that prints a list through emitList.
	list *listSpec
}

// An enum is the set of values a flag takes; list: a comma-separated list
// of them (--kind landed,parked); fold: any case (the command lowercases it).
type enum struct {
	values     []string
	list, fold bool
}

func oneOf(v ...string) enum  { return enum{values: v} }
func listOf(v ...string) enum { return enum{values: v, list: true} }

// checkEnums checks every enum flag that was set; an empty value is no
// filter and passes.
func (s *cmdSpec) checkEnums(fs *flag.FlagSet) error {
	var err error
	fs.Visit(func(f *flag.Flag) {
		en, ok := s.enums[f.Name]
		if !ok || err != nil {
			return
		}
		vals := []string{f.Value.String()}
		if en.list {
			vals = strings.Split(vals[0], ",")
		}
		for _, v := range vals {
			if v = strings.TrimSpace(v); en.fold {
				v = strings.ToLower(v)
			}
			if v != "" && !slices.Contains(en.values, v) {
				err = usageErr("--%s %q is not one of: %s", f.Name, v, strings.Join(en.values, ", "))
				return
			}
		}
	})
	return err
}

type verbSpec struct {
	name string
	// args are the positional arguments (and any required flag), as shown
	// in the usage line: "ID", "QUESTION", "--from FILE|-".
	args    string
	summary string
	aliases []string
	// flags names the flags (of cmdSpec.flags) this verb reads, besides
	// the command's common ones.
	flags    []string
	examples []string
	schema   string
	// list: the verb prints a list through emitList.
	list *listSpec
}

// errHelpShown: the help was printed; the command exits 0.
var errHelpShown = errors.New("help shown")

// helpError is flag.ErrHelp with the FlagSet that saw it, so the help can
// list the command's own flags.
type helpError struct{ fs *flag.FlagSet }

func (h *helpError) Error() string { return flag.ErrHelp.Error() }
func (h *helpError) Unwrap() error { return flag.ErrHelp }

// flagSet returns a fresh FlagSet with the spec's flags defined.
func (s *cmdSpec) flagSet() *flag.FlagSet {
	fs := flag.NewFlagSet(s.name, flag.ContinueOnError)
	if s.flags != nil {
		s.flags(fs)
	}
	return fs
}

func (s *cmdSpec) verbNames() []string {
	var n []string
	for _, v := range s.verbs {
		n = append(n, v.name)
	}
	return n
}

// verbFlags are the flags a verb reads: its own and the common ones.
func (s *cmdSpec) verbFlags(v *verbSpec) []string {
	return append(append([]string{}, v.flags...), s.common...)
}

// match finds the verb that pos starts with (the longest name wins) and
// returns it with the arguments after it.
func (s *cmdSpec) match(pos []string) (*verbSpec, []string) {
	var best *verbSpec
	n := 0
	for i := range s.verbs {
		v := &s.verbs[i]
		for _, name := range append([]string{v.name}, v.aliases...) {
			w := strings.Fields(name)
			if len(w) > len(pos) || len(w) <= n {
				continue
			}
			if strings.Join(pos[:len(w)], " ") == name {
				best, n = v, len(w)
			}
		}
	}
	if best == nil {
		return nil, pos
	}
	return best, pos[n:]
}

// wantVerbs is the usage error for a missing or unknown verb: it lists
// exactly the spec's verbs.
func (s *cmdSpec) wantVerbs(got string) error {
	want := strings.Join(s.verbNames(), ", ")
	if got == "" {
		return usageErr("want a verb: %s", want)
	}
	return usageErr("unknown %s verb %q: want %s", s.name, got, want)
}

// splitHelp takes -h, --help and -help out of a command line (not after
// "--") and says whether one was there.
func splitHelp(args []string) ([]string, bool) {
	var rest []string
	asked := false
	for i, a := range args {
		if a == "--" {
			rest = append(rest, args[i:]...)
			break
		}
		if a == "-h" || a == "--help" || a == "-help" {
			asked = true
			continue
		}
		rest = append(rest, a)
	}
	return rest, asked
}

// flagErr is the usage error for a bad flag: it names the valid ones.
func flagErr(err error, names string, valid []string) error {
	sort.Strings(valid)
	for i := range valid {
		valid[i] = "--" + valid[i]
	}
	if len(valid) == 0 {
		return usageErr("%v (%s takes no flags)", err, names)
	}
	return usageErr("%v (%s takes %s)", err, names, strings.Join(valid, ", "))
}

func allFlags(fs *flag.FlagSet) []string {
	var n []string
	fs.VisitAll(func(f *flag.Flag) { n = append(n, f.Name) })
	return n
}

// parseVerb parses a command line of the spec's command: flags anywhere,
// then the verb and its arguments. --help (or -h) prints the command's or
// the verb's help and returns errHelpShown. A flag of another verb, or an
// enum flag's unknown value, is a usage error. Nothing here touches the
// hub.
func parseVerb(e *Env, s *cmdSpec, fs *flag.FlagSet, args []string) (*verbSpec, []string, error) {
	rest, asked := splitHelp(args)
	asked = asked || (len(args) == 0 && s.bareHelp)
	pos, err := parse(fs, rest)
	if asked {
		// Help wins over any other mistake on the line.
		v, _ := s.match(pos)
		if v == nil {
			writeCmdHelp(e.Stdout, s, fs)
		} else {
			writeVerbHelp(e.Stdout, s, v, fs)
		}
		return nil, nil, errHelpShown
	}
	if err != nil {
		if v, _ := s.match(pos); v != nil {
			return nil, nil, flagErr(err, fs.Name()+" "+v.name, s.verbFlags(v))
		}
		return nil, nil, flagErr(err, fs.Name(), allFlags(fs))
	}
	if len(pos) == 0 && s.defaultVerb != "" {
		pos = []string{s.defaultVerb}
	}
	if len(pos) == 0 {
		return nil, nil, s.wantVerbs("")
	}
	v, rest := s.match(pos)
	if v == nil {
		return nil, nil, s.wantVerbs(pos[0])
	}
	var stray string
	fs.Visit(func(f *flag.Flag) {
		if stray == "" && !slices.Contains(s.verbFlags(v), f.Name) {
			stray = f.Name
		}
	})
	if stray != "" {
		return nil, nil, flagErr(fmt.Errorf("--%s is not a flag of %s %s", stray, s.name, v.name), s.name+" "+v.name, s.verbFlags(v))
	}
	if err := s.checkEnums(fs); err != nil {
		return nil, nil, err
	}
	return v, rest, nil
}

// parseCmd parses the command line of a verbless spec command: flags
// anywhere, and the positional arguments it returns. --help prints the
// help and returns errHelpShown; an enum flag's unknown value is a usage
// error. Nothing here touches the hub.
func parseCmd(e *Env, s *cmdSpec, fs *flag.FlagSet, args []string) ([]string, error) {
	rest, asked := splitHelp(args)
	pos, err := parse(fs, rest)
	if asked {
		writeCmdHelp(e.Stdout, s, fs)
		return nil, errHelpShown
	}
	if err != nil {
		return nil, flagErr(err, fs.Name(), allFlags(fs))
	}
	if err := s.checkEnums(fs); err != nil {
		return nil, err
	}
	return pos, nil
}

// noArgs is the usage error for positional arguments a command does not
// take.
func noArgs(pos []string) error {
	if len(pos) > 0 {
		return usageErr("unexpected argument %q", pos[0])
	}
	return nil
}

// usageLine is the command's one-line usage, generated from its verbs.
func (s *cmdSpec) usageLine() string {
	if len(s.verbs) == 0 {
		if len(allFlags(s.flagSet())) == 0 {
			return s.args
		}
		return strings.TrimSpace(s.args + " [flags]")
	}
	var parts []string
	for _, v := range s.verbs {
		p := strings.TrimSpace(v.name + " " + v.args)
		if v.name == s.defaultVerb {
			p = strings.TrimSpace("[" + v.name + "] " + v.args)
		}
		parts = append(parts, p)
	}
	fl := "  [flags]"
	if len(allFlags(s.flagSet())) == 0 {
		fl = ""
	}
	return strings.Join(parts, " | ") + fl
}

func writeCmdHelp(w io.Writer, s *cmdSpec, fs *flag.FlagSet) {
	also := ""
	if old := formerName(s.name); old != "" {
		also = "Also spelled: comebye " + old + ".\n"
	}
	if len(s.verbs) == 0 {
		fmt.Fprintf(w, "usage: comebye %s\n\n%s\n%s", strings.TrimSpace(s.name+" "+s.usageLine()), s.summary, also)
		if len(allFlags(fs)) > 0 {
			fmt.Fprintln(w, "\nFlags:")
			writeFlags(w, fs, nil, s)
		}
		writeExamples(w, s.examples)
		if s.schema != "" {
			fmt.Fprintf(w, "\n%s\n", strings.TrimRight(s.schema, "\n"))
		}
		if s.list != nil {
			fmt.Fprintf(w, "\n%s\n", s.list.helpText())
		}
		return
	}
	verb := "VERB"
	if s.defaultVerb != "" {
		verb = "[VERB]"
	}
	fmt.Fprintf(w, "usage: comebye %s %s [flags]\n\n%s\n%s\nVerbs:\n", s.name, verb, s.summary, also)
	for _, v := range s.verbs {
		fmt.Fprintf(w, "  %s\n      %s\n", strings.TrimSpace(v.name+" "+v.args), v.summary)
	}
	if s.defaultVerb != "" {
		fmt.Fprintf(w, "\nWith no verb, comebye %s is comebye %s %s.\n", s.name, s.name, s.defaultVerb)
	}
	if len(allFlags(fs)) > 0 {
		fmt.Fprintln(w, "\nFlags:")
		writeFlags(w, fs, nil, s)
	}
	writeExamples(w, s.examples)
	if s.schema != "" {
		fmt.Fprintf(w, "\n%s\n", strings.TrimRight(s.schema, "\n"))
	}
	fmt.Fprintf(w, "\n`comebye %s VERB --help` shows one verb's flags and examples.\n", s.name)
}

func writeVerbHelp(w io.Writer, s *cmdSpec, v *verbSpec, fs *flag.FlagSet) {
	fl := " [flags]"
	if len(s.verbFlags(v)) == 0 {
		fl = ""
	}
	fmt.Fprintf(w, "usage: comebye %s %s%s\n\n%s\n", s.name, strings.TrimSpace(v.name+" "+v.args), fl, v.summary)
	if len(v.aliases) > 0 {
		fmt.Fprintf(w, "Also spelled: %s.\n", strings.Join(v.aliases, ", "))
	}
	if names := s.verbFlags(v); len(names) > 0 {
		fmt.Fprintln(w, "\nFlags:")
		writeFlags(w, fs, names, s)
	}
	writeExamples(w, v.examples)
	if v.schema != "" {
		fmt.Fprintf(w, "\n%s\n", strings.TrimRight(v.schema, "\n"))
	}
	if v.list != nil {
		fmt.Fprintf(w, "\n%s\n", v.list.helpText())
	}
}

func writeExamples(w io.Writer, ex []string) {
	if len(ex) == 0 {
		return
	}
	fmt.Fprintln(w, "\nExamples:")
	for _, e := range ex {
		fmt.Fprintf(w, "  %s\n", e)
	}
}

// writeFlags prints fs's flags (only those named in only, when it is not
// nil), sorted, each with its value placeholder, description and default.
// s names enum values and placeholders.
func writeFlags(w io.Writer, fs *flag.FlagSet, only []string, s *cmdSpec) {
	keep := map[string]bool{}
	for _, n := range only {
		keep[n] = true
	}
	fs.VisitAll(func(f *flag.Flag) {
		if only != nil && !keep[f.Name] {
			return
		}
		fmt.Fprintf(w, "  --%s", f.Name)
		if p := s.placeholder(f); p != "" {
			fmt.Fprintf(w, " %s", p)
		}
		fmt.Fprintf(w, "\n      %s", strings.ReplaceAll(f.Usage, "\n", "\n      "))
		if !zeroDefault(f) {
			fmt.Fprintf(w, " (default %s)", f.DefValue)
		}
		if en, ok := s.enum(f.Name); ok && len(strings.Join(en.values, "|")) > maxEnumPlaceholder {
			list := ""
			if en.list {
				list = ", comma-separated"
			}
			fmt.Fprintf(w, "\n      one of%s: %s", list, strings.Join(en.values, ", "))
		}
		fmt.Fprintln(w)
	})
}

// maxEnumPlaceholder: an enum whose values are longer than this lists them
// on a line of their own.
const maxEnumPlaceholder = 48

func (s *cmdSpec) enum(name string) (enum, bool) {
	if s == nil {
		return enum{}, false
	}
	en, ok := s.enums[name]
	return en, ok
}

// placeholder names a flag's value: the spec's own name for it, an enum's
// values, else its type.
func (s *cmdSpec) placeholder(f *flag.Flag) string {
	if s != nil {
		if p, ok := s.placeholders[f.Name]; ok {
			return p
		}
		if en, ok := s.enums[f.Name]; ok {
			p := strings.Join(en.values, "|")
			if len(p) > maxEnumPlaceholder {
				return strings.ToUpper(f.Name) // its values get a line of their own
			}
			if en.list {
				p += "[,…]"
			}
			return p
		}
	}
	return flagPlaceholder(f)
}

// flagPlaceholder names a flag's value by its type: STRING, INT, DURATION,
// VALUE (repeatable); "" for a boolean.
func flagPlaceholder(f *flag.Flag) string {
	if b, ok := f.Value.(interface{ IsBoolFlag() bool }); ok && b.IsBoolFlag() {
		return ""
	}
	// Without backquotes, UnquoteUsage names the value by its type.
	name, _ := flag.UnquoteUsage(&flag.Flag{Value: f.Value, Usage: strings.ReplaceAll(f.Usage, "`", "")})
	if name == "" {
		name = "value"
	}
	return strings.ToUpper(name)
}

func zeroDefault(f *flag.Flag) bool {
	switch f.DefValue {
	case "", "0", "false", "0s", "[]":
		return true
	}
	return false
}

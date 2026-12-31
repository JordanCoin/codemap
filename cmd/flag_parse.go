package cmd

import "flag"

// ParseInterspersed parses args with fs and returns the positional ones. Go's
// flag package stops at the first positional argument, so `codemap . --deps`
// would drop --deps and answer a different question; parsing resumes after
// each one instead. A "--" ends the flags, as it does for flag.Parse.
func ParseInterspersed(fs *flag.FlagSet, args []string) ([]string, error) {
	var positionals []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		rest := fs.Args()
		if len(rest) == 0 {
			return positionals, nil
		}
		if parsed := len(args) - len(rest); parsed > 0 && args[parsed-1] == "--" {
			return append(positionals, rest...), nil
		}
		positionals = append(positionals, rest[0])
		args = rest[1:]
	}
}

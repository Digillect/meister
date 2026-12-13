package cli

import (
	"errors"
	"fmt"
	"io"

	"github.com/Digillect/meister/internal/release"
	"github.com/spf13/pflag"
)

func runBake(args []string, stdout io.Writer) error {
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" {
		_, err := fmt.Fprintln(stdout, "meister bake <generate|extract> [options]")
		return err
	}

	fs := pflag.NewFlagSet(args[0], pflag.ContinueOnError)
	fs.SetOutput(io.Discard)
	plan := fs.String("plan", "", "single component plan (required)")
	output := fs.String("output", "", "new file (default stdout)")
	help := fs.BoolP("help", "h", false, "show options")

	var (
		input string
		count bool
	)

	switch args[0] {
	case "generate":
		fs.StringVar(&input, "template", "", "project JSON template (required)")
		fs.BoolVar(&count, "print-count", false, "print target count after writing --output")
	case "extract":
		fs.StringVar(&input, "metadata", "", "Bake metadata file (required for builds)")
	default:
		return fmt.Errorf("unknown bake command %q", args[0])
	}

	if err := fs.Parse(args[1:]); err != nil {
		return err
	}

	if *help {
		_, err := fmt.Fprint(stdout, fs.FlagUsages())
		return err
	}

	if fs.NArg() != 0 {
		return errors.New("unexpected bake arguments")
	}

	if count && *output == "" {
		return errors.New("--print-count requires --output")
	}

	p, err := release.LoadPlan(*plan)
	if err != nil {
		return err
	}

	var (
		result any
		n      int
	)

	if args[0] == "generate" {
		var config release.BakeConfig

		config, err = p.GenerateBake(input)
		n = len(config.Target)
		result = config
	} else {
		result, err = p.ExtractBake(input)
	}

	if err != nil {
		return err
	}

	data, err := encodeJSON(result)
	if err != nil {
		return err
	}

	if *output == "" {
		_, err = stdout.Write(data)
		return err
	}

	if err := publish(*output, data); err != nil {
		return err
	}

	if count {
		_, err = fmt.Fprintln(stdout, n)
	}

	return err
}

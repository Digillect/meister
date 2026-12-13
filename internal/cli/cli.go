package cli

import (
	"context"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"

	"github.com/Digillect/meister/internal/project"
	"github.com/Digillect/meister/internal/release"
	"github.com/spf13/pflag"
)

const usage = `meister <command> [options]
  components          List components, directories and image counts
  describe [name]     Show normalized declarations
  version [name]      Compute component versions
  plan [name]         Decide which images to build or reuse
  targets             List image names from a saved plan
  image NAME          Read an image record or field from a saved plan
  bake generate       Generate Buildx Bake targets from a plan and template
  bake extract        Extract published digests from Buildx metadata
  verify              Check a plan and produce one result
  collect             Assemble all results into components.yaml
Use meister <command> --help for options, or meister --version for the CLI version.
`

type options struct {
	command, commit, name     string
	format, output            string
	plan, built               string
	action, field             string
	results, application, ref string
	run                       release.Run
	help                      bool
}

func (o *options) flags() (*pflag.FlagSet, error) {
	fs := pflag.NewFlagSet(o.command, pflag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.BoolVarP(&o.help, "help", "h", false, "show options")
	fs.StringVar(&o.output, "output", "", "new file (default stdout)")

	if o.command == "targets" || o.command == "image" {
		fs.StringVar(&o.plan, "plan", "", "single component plan (required)")
		fs.StringVar(&o.format, "format", "text", "text or json")

		if o.command == "targets" {
			fs.StringVar(&o.action, "action", "", "filter by build or reuse (default all)")
		} else {
			fs.StringVar(&o.field, "field", "", `dotted field path (escape dots with \.); omit for full JSON record`)
		}

		return fs, nil
	}

	fs.StringVar(&o.commit, "commit", "HEAD", "Git revision")

	switch o.command {
	case "components", "describe", "version":
		fs.StringVar(&o.format, "format", "text", "text or json")
	case "plan", "verify", "collect":
		fs.StringVar(&o.run.Registry, "registry", "", "registry host/namespace (MEISTER_REGISTRY)")
		fs.StringVar(&o.run.ID, "run-id", "", "optional CI run identifier (MEISTER_RUN_ID)")
	default:
		return nil, fmt.Errorf("unknown command %q", o.command)
	}

	if o.command == "plan" || o.command == "verify" {
		fs.IntVar(&o.run.Jobs, "jobs", 4, "concurrent registry checks")
	}

	switch o.command {
	case "verify":
		fs.StringVar(&o.plan, "plan", "", "single component plan")
		fs.StringVar(&o.built, "built", "", "published digest map")
	case "collect":
		fs.StringVar(&o.results, "results", "", "directory of verified results")
		fs.StringVar(&o.application, "application", "", "application name (MEISTER_APPLICATION)")
		fs.StringVar(&o.ref, "ref", "", "informational Git ref")
	}

	return fs, nil
}

func (o *options) validate(fs *pflag.FlagSet) error {
	if fs.Changed("format") && o.format != "text" && o.format != "json" {
		return fmt.Errorf("expected text or json")
	}

	if o.command == "targets" || o.command == "image" {
		return o.validateQuery(fs)
	}

	if !fs.Changed("registry") {
		o.run.Registry = os.Getenv("MEISTER_REGISTRY")
	}

	if !fs.Changed("run-id") {
		o.run.ID = os.Getenv("MEISTER_RUN_ID")
	}

	if !fs.Changed("application") {
		o.application = os.Getenv("MEISTER_APPLICATION")
	}

	acceptsName := o.command == "describe" || o.command == "version" || o.command == "plan"

	o.name = fs.Arg(0)
	if fs.NArg() > 1 || fs.NArg() == 1 && (!acceptsName || !project.ValidName(o.name)) {
		return fmt.Errorf("unexpected arguments")
	}

	if fs.Changed("jobs") && o.run.Jobs < 1 {
		return fmt.Errorf("jobs must be positive")
	}

	if o.command == "collect" && o.results == "" {
		return fmt.Errorf("--results is required")
	}

	return nil
}

func (o options) execute(ctx context.Context) ([]byte, error) {
	if o.command == "targets" || o.command == "image" {
		return o.query()
	}

	snapshot, err := project.Discover(o.commit)
	if err != nil {
		return nil, err
	}

	o.run.Snapshot = snapshot

	names := slices.Sorted(maps.Keys(snapshot.Components))
	if o.name != "" {
		if snapshot.Components[o.name] == nil {
			return nil, fmt.Errorf("unknown component %q", o.name)
		}

		names = []string{o.name}
	}

	switch o.command {
	case "plan":
		plans, err := o.run.Plans(ctx, names)
		if err != nil {
			return nil, err
		}

		return encodeJSON(selectResult(plans, o.name))
	case "verify":
		result, err := o.run.Verify(ctx, o.plan, o.built)
		if err != nil {
			return nil, err
		}

		return encodeJSON(result)
	case "collect":
		manifest, err := o.run.Collect(o.results, o.application, o.ref)
		if err != nil {
			return nil, err
		}

		return encodeManifest(manifest)
	default:
		return o.overview(names)
	}
}

func Run(ctx context.Context, args []string, stdout io.Writer) error {
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" {
		_, err := io.WriteString(stdout, usage)
		return err
	}

	if args[0] == "bake" {
		return runBake(args[1:], stdout)
	}

	o := options{command: args[0]}

	fs, err := o.flags()
	if err != nil {
		return err
	}

	if err := fs.Parse(args[1:]); err != nil {
		return err
	}

	if o.help {
		_, err := fmt.Fprint(stdout, fs.FlagUsages())
		return err
	}

	if err := o.validate(fs); err != nil {
		return err
	}

	data, err := o.execute(ctx)
	if err != nil {
		return err
	}

	if o.output != "" {
		return publish(o.output, data)
	}

	_, err = stdout.Write(data)

	return err
}

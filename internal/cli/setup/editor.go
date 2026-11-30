package setup

import (
	"errors"
	"fmt"
	"maps"
	"math"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"charm.land/huh/v2"
	"github.com/illusions-lab/Ephemera/internal/config"
	"github.com/illusions-lab/Ephemera/internal/image"
	"go.yaml.in/yaml/v3"
)

// Edit opens an existing configuration without applying it to the service.
func Edit(path string) error {
	cfg, err := config.Load(path)
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("no configuration at %s; run ephe setup first", path)
	}
	if err != nil {
		return err
	}
	before, err := yaml.Marshal(cfg)
	if err != nil {
		return err
	}
	var notice string
	for {
		var choice string
		err := huh.NewSelect[string]().Title("Ephemera configuration").
			Description(strings.Join([]string{poolPreview(cfg), notice}, "\n")).
			Options(
				huh.NewOption("Job intake and images", "pools"),
				huh.NewOption("Advanced host settings", "host"),
				huh.NewOption("Custom image sources", "sources"),
				huh.NewOption("GitHub connection", "github"),
				huh.NewOption("Review changes and save", "save"),
				huh.NewOption("Exit", "exit"),
			).Value(&choice).Run()
		if errors.Is(err, huh.ErrUserAborted) {
			choice, err = "exit", nil
		}
		if err != nil {
			return err
		}
		notice = ""
		switch choice {
		case "pools":
			draft := cfg
			draft.RunnerPools = maps.Clone(cfg.RunnerPools)
			if draft.RunnerPools == nil && draft.Runner.Execute {
				draft.RunnerPools = map[string]config.RunnerPool{"default": draft.AsRunnerPool()}
			}
			if err = reviewPools(&draft, "Edit runner pools", "Return to configuration"); err == nil {
				cfg = configurationForSave(draft)
			}
		case "host":
			err = editHostSettings(&cfg)
		case "sources":
			err = editImageSource(&cfg)
		case "github":
			err = editGitHub(&cfg)
		case "save", "exit":
			data, marshalErr := yaml.Marshal(cfg)
			if marshalErr != nil {
				return marshalErr
			}
			changes, diffErr := configChanges(before, data)
			if diffErr != nil {
				return diffErr
			}
			if choice == "exit" {
				if changes == "" {
					return nil
				}
				discard, confirmErr := confirmSetup("Discard unsaved changes?", "The saved configuration will be kept.")
				if discard && confirmErr == nil {
					return nil
				}
				err = confirmErr
				break
			}
			if changes == "" {
				notice = "No changes to save."
				continue
			}
			if err = cfg.Validate(); err != nil {
				break
			}
			fmt.Println(changes)
			save, confirmErr := confirmSetup("Save these changes?", path+"\n"+poolPreview(cfg))
			if confirmErr != nil || !save {
				err = confirmErr
				break
			}
			if err = SaveEditedConfig(path, before, data); err == nil {
				apply := "ephe config apply"
				if runtime.GOOS == "linux" {
					apply = "sudo ephe config apply"
				}
				fmt.Printf("Saved %s\nRun %s to apply the changes.\n", path, apply)
				return nil
			}
		}
		if err != nil && !errors.Is(err, huh.ErrUserAborted) {
			notice = err.Error()
		}
	}
}

func editRunnerGroup(cfg *config.Config) error {
	group := cfg.RunnerGroup()
	if err := huh.NewInput().Title("GitHub Runner Group").Description("Default is the standard group.").Value(&group).Validate(requiredInput).Run(); err != nil {
		return err
	}
	if strings.TrimSpace(group) != cfg.RunnerGroup() {
		cfg.GitHub.RunnerGroup = strings.TrimSpace(group)
	}
	return nil
}

func editHostSettings(cfg *config.Config) error {
	runner, vm := cfg.Runner, cfg.VM
	startup, idle := runner.StartupTimeout.String(), runner.IdleTimeout.String()
	reserve, cacheMax := strconv.Itoa(vm.HostDiskReserveGiB), strconv.Itoa(vm.CacheMaxGiB)
	retained := strconv.Itoa(vm.ExtraRetainedImages)
	prefix := cfg.GitHub.RoutePrefix
	auto := runner.ImageAutoUpdate == nil || *runner.ImageAutoUpdate
	fields := []huh.Field{
		huh.NewInput().Title("Runner startup timeout").Value(&startup).Validate(positiveDuration),
		huh.NewInput().Title("Runner idle timeout").Value(&idle).Validate(positiveDuration),
		huh.NewInput().Title("Guest data directory").Value(&vm.DataDir),
		huh.NewInput().Title("Routing prefix").Description("Blank uses ephemera. This changes the unversioned routes.").Value(&prefix),
		huh.NewInput().Title("Host disk reserve (GiB)").Value(&reserve).Validate(intRange(0, math.MaxInt32)),
		huh.NewInput().Title("Image cache soft limit (GiB)").Value(&cacheMax).Validate(intRange(0, math.MaxInt32)),
		huh.NewInput().Title("Retained images").Value(&retained).Validate(intRange(0, 100)),
		huh.NewConfirm().Title("Clean up retired images under disk pressure?").Value(&vm.PruneOnDiskPressure),
		huh.NewConfirm().Title("Enable automatic runner image updates?").Value(&auto),
	}
	if vm.Backend == "qemu" {
		fields = append(fields, huh.NewInput().Title("Image cache directory").Value(&vm.ImageCacheDir))
	}
	if err := huh.NewForm(huh.NewGroup(fields...)).Run(); err != nil {
		return err
	}
	runner.StartupTimeout, _ = time.ParseDuration(strings.TrimSpace(startup))
	runner.IdleTimeout, _ = time.ParseDuration(strings.TrimSpace(idle))
	runner.ImageAutoUpdate = &auto
	vm.DataDir, vm.ImageCacheDir = strings.TrimSpace(vm.DataDir), strings.TrimSpace(vm.ImageCacheDir)
	vm.HostDiskReserveGiB, _ = strconv.Atoi(strings.TrimSpace(reserve))
	vm.CacheMaxGiB, _ = strconv.Atoi(strings.TrimSpace(cacheMax))
	vm.ExtraRetainedImages, _ = strconv.Atoi(strings.TrimSpace(retained))
	cfg.Runner, cfg.VM = runner, vm
	cfg.GitHub.RoutePrefix = strings.TrimSpace(prefix)
	return nil
}

func parseExtraLabels(value string) []string {
	result := []string{}
	seen := make(map[string]bool)
	for _, label := range strings.Split(value, ",") {
		label = strings.TrimSpace(label)
		key := strings.ToLower(label)
		if label != "" && !seen[key] {
			seen[key] = true
			result = append(result, label)
		}
	}
	return result
}

func editGitHub(cfg *config.Config) error {
	github := cfg.GitHub
	var app, installation string
	if github.AppID > 0 {
		app = strconv.FormatInt(github.AppID, 10)
	}
	if github.InstallationID > 0 {
		installation = strconv.FormatInt(github.InstallationID, 10)
	}
	err := huh.NewForm(huh.NewGroup(
		huh.NewInput().Title("GitHub repository or organization URL").Value(&github.ScopeURL).Validate(config.ValidateScope),
		huh.NewInput().Title("GitHub App ID").Value(&app).Validate(positiveNumber),
		huh.NewInput().Title("GitHub App installation ID").Value(&installation).Validate(positiveNumber),
	)).Run()
	if err != nil {
		return err
	}
	github.AppID, _ = strconv.ParseInt(strings.TrimSpace(app), 10, 64)
	github.InstallationID, _ = strconv.ParseInt(strings.TrimSpace(installation), 10, 64)
	draft := *cfg
	draft.GitHub = github
	if err := editRunnerGroup(&draft); err != nil {
		return err
	}
	*cfg = draft
	return nil
}

func editImageSource(cfg *config.Config) error {
	platform := image.Platform{Tag: "ubuntu", Arch: "amd64"}
	platforms := make([]huh.Option[image.Platform], 0, 6)
	for _, tag := range []string{"ubuntu", image.Ubuntu2604, "windows"} {
		for _, arch := range []string{"amd64", "arm64"} {
			p := image.Platform{Tag: tag, Arch: arch}
			label := p.String()
			if _, custom := cfg.ImageSources[tag][arch]; custom {
				label += " (custom)"
			}
			platforms = append(platforms, huh.NewOption(label, p))
		}
	}
	if err := huh.NewSelect[image.Platform]().Title("Image source platform").Options(platforms...).Value(&platform).Run(); err != nil {
		return err
	}
	source, custom := cfg.ImageSources[platform.Tag][platform.Arch]
	if custom {
		var action string
		if err := huh.NewSelect[string]().Title(platform.String()).Options(
			huh.NewOption("Edit custom source", "edit"), huh.NewOption("Remove custom source", "remove"),
		).Value(&action).Run(); err != nil {
			return err
		}
		if action == "remove" {
			delete(cfg.ImageSources[platform.Tag], platform.Arch)
			if len(cfg.ImageSources[platform.Tag]) == 0 {
				delete(cfg.ImageSources, platform.Tag)
			}
			return nil
		}
	} else {
		source, _ = image.DefaultSource(platform)
	}
	if err := huh.NewForm(huh.NewGroup(
		huh.NewInput().Title("Base image URL").Value(&source.BaseURL),
		huh.NewInput().Title("Base image SHA-256").Value(&source.BaseSHA256),
		huh.NewInput().Title("Runner version").Value(&source.RunnerVersion),
		huh.NewInput().Title("Runner archive SHA-256").Value(&source.RunnerSHA256),
		huh.NewInput().Title("Ubuntu snapshot timestamp (optional)").Value(&source.Snapshot),
	)).Run(); err != nil {
		return err
	}
	if err := source.Validate(); err != nil {
		return err
	}
	if cfg.ImageSources == nil {
		cfg.ImageSources = make(map[string]map[string]image.Source)
	}
	if cfg.ImageSources[platform.Tag] == nil {
		cfg.ImageSources[platform.Tag] = make(map[string]image.Source)
	}
	cfg.ImageSources[platform.Tag][platform.Arch] = source
	return nil
}

func requiredInput(value string) error {
	if strings.TrimSpace(value) == "" {
		return errors.New("enter a value")
	}
	return nil
}

func intRange(minimum, maximum int) func(string) error {
	return func(value string) error {
		n, err := strconv.Atoi(strings.TrimSpace(value))
		if err != nil || n < minimum || n > maximum {
			return fmt.Errorf("enter an integer between %d and %d", minimum, maximum)
		}
		return nil
	}
}

// ConfigChanges reports the affected settings using their YAML field names.
func ConfigChanges(before, after config.Config) (string, error) {
	oldData, err := yaml.Marshal(before)
	if err != nil {
		return "", err
	}
	newData, err := yaml.Marshal(after)
	if err != nil {
		return "", err
	}
	return configChanges(oldData, newData)
}

func configChanges(before, after []byte) (string, error) {
	oldFields, newFields := make(map[string]string), make(map[string]string)
	for _, item := range []struct {
		data   []byte
		fields map[string]string
	}{{before, oldFields}, {after, newFields}} {
		var document map[string]any
		if err := yaml.Unmarshal(item.data, &document); err != nil {
			return "", err
		}
		flattenConfig("", document, item.fields)
	}
	fields := maps.Clone(oldFields)
	maps.Copy(fields, newFields)
	var changes strings.Builder
	for _, field := range slices.Sorted(maps.Keys(fields)) {
		old, beforeOK := oldFields[field]
		new, afterOK := newFields[field]
		if beforeOK == afterOK && old == new {
			continue
		}
		if !beforeOK {
			old = "(unset)"
		}
		if !afterOK {
			new = "(unset)"
		}
		fmt.Fprintf(&changes, "%s  %s → %s\n", field, old, new)
	}
	return changes.String(), nil
}

func flattenConfig(prefix string, document map[string]any, fields map[string]string) {
	for key, value := range document {
		if nested, ok := value.(map[string]any); ok {
			flattenConfig(prefix+key+".", nested, fields)
		} else {
			fields[prefix+key] = fmt.Sprint(value)
		}
	}
}

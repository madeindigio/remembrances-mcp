package config

import (
	"reflect"
	"strings"
	"testing"

	"github.com/spf13/viper"
)

func TestCodeToolsRootsParsing(t *testing.T) {
	c := &Config{CodeToolsRoots: " /srv/code , ,/home/dev/src "}
	if got, want := c.GetCodeToolsRoots(), []string{"/srv/code", "/home/dev/src"}; !reflect.DeepEqual(got, want) {
		t.Errorf("GetCodeToolsRoots() = %v, want %v", got, want)
	}
	if got := (&Config{}).GetCodeToolsRoots(); len(got) != 0 {
		t.Errorf("the default is %v, want empty", got)
	}
}

func TestCodeToolsRootsFromYAMLListAndEnv(t *testing.T) {
	v := viper.New()
	v.SetConfigType("yaml")
	if err := v.ReadConfig(strings.NewReader("code-tools-roots:\n  - /srv/a\n  - /srv/b\n")); err != nil {
		t.Fatal(err)
	}
	normalizeCommaList(v, "code-tools-roots")
	if got := v.GetString("code-tools-roots"); got != "/srv/a,/srv/b" {
		t.Errorf("a YAML list normalised to %q", got)
	}

	t.Setenv("GOMEM_CODE_TOOLS_ROOTS", "/srv/x,/srv/y")
	e := viper.New()
	e.SetEnvPrefix("GOMEM")
	e.SetEnvKeyReplacer(strings.NewReplacer("-", "_"))
	e.AutomaticEnv()
	var cfg Config
	_ = e.BindEnv("code-tools-roots")
	if err := e.Unmarshal(&cfg); err != nil {
		t.Fatal(err)
	}
	if got := cfg.GetCodeToolsRoots(); !reflect.DeepEqual(got, []string{"/srv/x", "/srv/y"}) {
		t.Errorf("GOMEM_CODE_TOOLS_ROOTS gave %v", got)
	}
}

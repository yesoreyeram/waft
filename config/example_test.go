package config_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/yesoreyeram/waft/config"
)

// Config is a program's configuration: a plain struct with defaults set in
// code and its own Validate method.
type Config struct {
	HTTP HTTP `yaml:"http"`
	DB   DB   `yaml:"db"`
}

type HTTP struct {
	Addr    string        `yaml:"addr"`
	Timeout time.Duration `yaml:"timeout"`
	Origins []string      `yaml:"origins"`
}

type DB struct {
	User     config.Sensitive `yaml:"user"`
	Password config.SecretRef `yaml:"password"`
}

func (c Config) Validate() error {
	var errs config.Errors
	errs.Nest("http", c.HTTP.Validate())
	if c.DB.Password.IsZero() {
		errs.Add("db.password", "must be set")
	}
	return errs.Err()
}

func (h HTTP) Validate() error {
	var errs config.Errors
	if h.Addr == "" {
		errs.Add("addr", "must not be empty")
	}
	if h.Timeout <= 0 {
		errs.Addf("timeout", "must be positive, got %s", h.Timeout)
	}
	return errs.Err()
}

func Example() {
	dir, _ := os.MkdirTemp("", "config")
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "waft.yaml")
	os.WriteFile(path, []byte(`
http:
  addr: ":8080"
db:
  user: reporting
  password: vault://kv/waft/db#password
`), 0o600)

	cfg := Config{HTTP: HTTP{Timeout: 30 * time.Second}} // defaults
	if err := config.Load(context.Background(), path, &cfg); err != nil {
		fmt.Println(err)
		return
	}
	env := config.Env{
		"WAFT_HTTP_ADDR":    &cfg.HTTP.Addr,
		"WAFT_HTTP_ORIGINS": &cfg.HTTP.Origins,
	}
	// A real program passes os.LookupEnv.
	vars := map[string]string{"WAFT_HTTP_ORIGINS": "https://grafana.example.com, https://app.example.com"}
	lookup := func(name string) (string, bool) { v, ok := vars[name]; return v, ok }
	if err := env.Apply(lookup); err != nil {
		fmt.Println(err)
		return
	}
	if err := cfg.Validate(); err != nil {
		fmt.Println(err)
		return
	}
	out, _ := config.Describe(cfg)
	fmt.Print(out)
	// Output:
	// http:
	//   addr: :8080
	//   timeout: 30s
	//   origins:
	//     - https://grafana.example.com
	//     - https://app.example.com
	// db:
	//   user: '[redacted]'
	//   password: vault://kv/waft/db#password
}

func ExampleErrors() {
	cfg := Config{HTTP: HTTP{Timeout: -time.Second}}
	fmt.Println(cfg.Validate())
	// Output:
	// http.addr: must not be empty
	// http.timeout: must be positive, got -1s
	// db.password: must be set
}

func ExampleDecode() {
	var cfg Config
	err := config.Decode([]byte("http:\n  adress: localhost\ndb:\n  password: hunter2\n"), &cfg)
	fmt.Println(err)
	// Output:
	// line 2: field adress not found in type config_test.HTTP
	// line 4: invalid secret reference: want env://NAME, file:///absolute/path or vault://path#key
}

func ExampleParseSecretRef() {
	ref, err := config.ParseSecretRef("env://DB_PASSWORD")
	fmt.Println(ref, ref.Scheme(), err)

	_, err = config.ParseSecretRef("hunter2")
	fmt.Println(err)
	// Output:
	// env://DB_PASSWORD env <nil>
	// invalid secret reference: want env://NAME, file:///absolute/path or vault://path#key
}

func ExampleSensitive() {
	user := config.NewSensitive("reporting")
	fmt.Println(user, user.Reveal())
	// Output: [redacted] reporting
}

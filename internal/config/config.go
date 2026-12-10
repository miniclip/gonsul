package config

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/miniclip/gonsul/internal/util"
	"github.com/namsral/flag"
)

const (
	StrategyDry  = "DRYRUN"
	StrategyOnce = "ONCE"
	StrategyPoll = "POLL"
	StrategyHook = "HOOK"
)

type Config struct {
	LogLevel        int
	Strategy        string
	RepoURL         string
	RepoSSHKey      string
	RepoSSHUser     string
	RepoBranch      string
	RepoRemoteName  string
	RepoBasePath    string
	RepoRootDir     string
	ConsulURL       string
	ConsulACL       string
	ConsulBasePath  string
	TLS             *tls.Config
	ExpandJSON      bool
	ExpandYAML      bool
	Secrets         map[string]string // nil without --secrets-file
	AllowDeletes    string            // true, false or skip
	PollInterval    int
	ValidExtensions []string // without dots
	KeepFileExt     bool
	Timeout         int
	ShowVersion     bool
}

// Cloning is false when gonsul reads a directory someone else checked out.
func (c Config) Cloning() bool { return c.RepoURL != "" }

func (c Config) DryRun() bool { return c.Strategy == StrategyDry }

// Load reads flags from args, GONSUL_* env vars and --config, in that order of precedence.
func Load(args []string) (Config, error) {
	var c Config
	var logLevel, extensions, secretsFile, caFile, certFile, keyFile string
	var skipVerify bool

	fs := flag.NewFlagSetWithEnvPrefix(os.Args[0], "GONSUL", flag.ExitOnError)
	fs.String(flag.DefaultConfigFlagname, "", "The path to a configuration file")
	fs.StringVar(&logLevel, "log-level", util.LogErr, fmt.Sprintf("The desired log level (%s, %s, %s)", util.LogErr, util.LogInfo, util.LogDebug))
	fs.StringVar(&c.Strategy, "strategy", StrategyOnce, fmt.Sprintf("The Gonsul operation mode (%s, %s, %s, %s)", StrategyDry, StrategyOnce, StrategyPoll, StrategyHook))
	fs.StringVar(&c.RepoURL, "repo-url", "", "The repository URL (Full URL with scheme)")
	fs.StringVar(&c.RepoSSHKey, "repo-ssh-key", "", "The SSH private key location (Full path)")
	fs.StringVar(&c.RepoSSHUser, "repo-ssh-user", "git", "The SSH user name")
	fs.StringVar(&c.RepoBranch, "repo-branch", "master", "Which branch should we look at")
	fs.StringVar(&c.RepoRemoteName, "repo-remote-name", "origin", "The repository remote name")
	fs.StringVar(&c.RepoBasePath, "repo-base-path", "/", "The base directory to look from inside the repo")
	fs.StringVar(&c.RepoRootDir, "repo-root", "/tmp/gonsul/repo", "The path where the repo will be downloaded to")
	fs.StringVar(&c.ConsulURL, "consul-url", "", "(REQUIRED) The Consul URL REST API endpoint (Full URL with scheme)")
	fs.StringVar(&c.ConsulACL, "consul-acl", "", "The Consul ACL to use (Must have write on the KV following --consul-base path)")
	fs.StringVar(&c.ConsulBasePath, "consul-base-path", "", "The base KV path will be prefixed to dir path")
	fs.StringVar(&caFile, "consul-ca-file", "", "PEM CA certificate(s) to verify Consul with, instead of the system roots")
	fs.StringVar(&certFile, "consul-cert-file", "", "PEM client certificate for mTLS with Consul (requires --consul-key-file)")
	fs.StringVar(&keyFile, "consul-key-file", "", "PEM client private key for mTLS with Consul (requires --consul-cert-file)")
	fs.BoolVar(&skipVerify, "skip-tls-certificate-validation", false, "Skip verifying Consul's TLS certificate. Insecure, for testing only (Default false)")
	fs.BoolVar(&c.ExpandJSON, "expand-json", false, "Expand and parse JSON files as full paths? (Default false)")
	fs.BoolVar(&c.ExpandYAML, "expand-yaml", false, "Expand and parse YAML files as full paths? (Default false)")
	fs.StringVar(&secretsFile, "secrets-file", "", "A key value json file with placeholders->secrets mapping, in order to do on the fly replace")
	fs.StringVar(&c.AllowDeletes, "allow-deletes", "false", "false, nothing will be done and a report on conflicting deletes will be shown; true: deletes reported conflitcs and proceeds; skip: reportes conflitcs, does not performe any deletes and proceeds syncing remaining files.) (Default false)")
	fs.IntVar(&c.PollInterval, "poll-interval", 60, "The number of seconds for the repository polling interval")
	fs.StringVar(&extensions, "input-ext", "json,txt,ini", "A comma separated list of file extensions valid as input")
	fs.BoolVar(&c.KeepFileExt, "keep-ext", false, "Do we want to keep file name extensions ? (If not set to true defaults by ommiting the file name extension.) (Default false)")
	fs.IntVar(&c.Timeout, "timeout", 5, "The number of seconds for the client to wait for a response from Consul")
	fs.BoolVar(&c.ShowVersion, "v", false, "Will show the Gonsul version")
	_ = fs.Parse(args) // ExitOnError

	if c.ShowVersion {
		return c, nil
	}

	if c.ConsulURL == "" || extensions == "" {
		fs.PrintDefaults()
		return c, errors.New("required flags not set")
	}
	if c.RepoRootDir == "" {
		return c, errors.New("--repo-root must not be empty")
	}

	for _, ext := range strings.Split(extensions, ",") {
		c.ValidExtensions = append(c.ValidExtensions, strings.Trim(ext, "."))
	}

	c.Strategy = strings.ToUpper(c.Strategy)
	switch c.Strategy {
	case StrategyDry, StrategyOnce, StrategyPoll, StrategyHook:
	default:
		return c, fmt.Errorf("strategy invalid, must be one of: %s, %s, %s, %s", StrategyDry, StrategyOnce, StrategyPoll, StrategyHook)
	}

	c.AllowDeletes = strings.ToLower(c.AllowDeletes)
	switch c.AllowDeletes {
	case "true", "false", "skip":
	default:
		return c, errors.New("AllowDelete method is invalid, please define one of the following valid options as argument: true, false, skip")
	}

	c.LogLevel = util.LogLevels[strings.ToUpper(logLevel)]
	if c.LogLevel == 0 {
		return c, fmt.Errorf("log level invalid, must be one of: %s, %s, %s", util.LogErr, util.LogInfo, util.LogDebug)
	}

	var err error
	if c.TLS, err = buildTLSConfig(skipVerify, caFile, certFile, keyFile); err != nil {
		return c, err
	}

	if secretsFile != "" {
		if c.Secrets, err = loadSecrets(secretsFile, c.RepoRootDir); err != nil {
			return c, err
		}
	}

	return c, nil
}

// loadSecrets reads a JSON object of placeholder -> secret.
func loadSecrets(secretsFile string, repoRootDir string) (map[string]string, error) {
	file := secretsFile
	if _, err := os.Stat(file); os.IsNotExist(err) {
		file = filepath.Join(repoRootDir, secretsFile)
		if _, err := os.Stat(file); os.IsNotExist(err) {
			return nil, fmt.Errorf("the provided secrets file (%s) cannot be found", secretsFile)
		}
	}

	content, err := os.ReadFile(file)
	if err != nil {
		return nil, fmt.Errorf("could not open file (%s). Error message: %s", secretsFile, err)
	}

	secrets := map[string]string{}
	if err := json.Unmarshal(content, &secrets); err != nil {
		return nil, fmt.Errorf("could not parse keys JSON file (%s). Error message: %s", secretsFile, err)
	}
	return secrets, nil
}

func buildTLSConfig(skipVerify bool, caFile, certFile, keyFile string) (*tls.Config, error) {
	tlsConfig := &tls.Config{InsecureSkipVerify: skipVerify}

	if caFile != "" {
		caPEM, err := os.ReadFile(caFile)
		if err != nil {
			return nil, fmt.Errorf("consul-ca-file: %w", err)
		}
		tlsConfig.RootCAs = x509.NewCertPool()
		if !tlsConfig.RootCAs.AppendCertsFromPEM(caPEM) {
			return nil, fmt.Errorf("consul-ca-file: no PEM certificates in %s", caFile)
		}
	}

	if (certFile == "") != (keyFile == "") {
		return nil, errors.New("consul-cert-file and consul-key-file must be set together")
	}
	if certFile != "" {
		cert, err := tls.LoadX509KeyPair(certFile, keyFile)
		if err != nil {
			return nil, fmt.Errorf("consul-cert-file/consul-key-file: %w", err)
		}
		tlsConfig.Certificates = []tls.Certificate{cert}
	}

	return tlsConfig, nil
}

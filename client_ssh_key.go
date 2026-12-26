package main

// `forge ssh-key`: manages a user's SSH public keys through the API.
//
//	forge ssh-key add <user> <key-file|-> [--json]
//	forge ssh-key list <user> [--json]
//	forge ssh-key remove <user> <id> [--json]
//
// add reads one public key line from a file, or from stdin when the argument
// is "-". The server validates it. Exit codes: 0 success, 1 failure, 2 usage.

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"text/tabwriter"
)

const sshKeyUsage = "usage: forge ssh-key add <user> <key-file|-> [--json] | list <user> [--json] | remove <user> <id> [--json]"

// runSSHKey handles `forge ssh-key ...` and returns the exit code.
func runSSHKey(args []string, stdout, stderr io.Writer) int {
	if len(args) < 1 {
		fmt.Fprintln(stderr, sshKeyUsage)
		return 2
	}
	var err error
	switch args[0] {
	case "add":
		err = sshKeyAdd(args[1:], stdout, stderr)
	case "list":
		err = sshKeyList(args[1:], stdout, stderr)
	case "remove":
		err = sshKeyRemove(args[1:], stdout, stderr)
	default:
		fmt.Fprintf(stderr, "unknown ssh-key command %q\n", args[0])
		fmt.Fprintln(stderr, sshKeyUsage)
		return 2
	}
	if err == nil {
		return 0
	}
	var u usageErr
	if errors.As(err, &u) {
		fmt.Fprintln(stderr, u.msg)
		fmt.Fprintln(stderr, sshKeyUsage)
		return 2
	}
	fmt.Fprintln(stderr, err)
	return 1
}

// sshKeysPath is /api/users/<user>/ssh-keys with the user escaped.
func sshKeysPath(user string) string {
	return "/api/users/" + url.PathEscape(user) + "/ssh-keys"
}

// checkUserArg rejects names the server would reject anyway, before any
// request is sent.
func checkUserArg(name string) error {
	if !nameRe.MatchString(name) {
		return usageErr{msg: "invalid user name"}
	}
	return nil
}

// sshKeyAdd uploads a public key for a user.
func sshKeyAdd(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("forge ssh-key add", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print the server's JSON")
	pos, err := sshKeyArgs("forge ssh-key add", fs, args, 2)
	if err != nil {
		return err
	}
	if err := checkUserArg(pos[0]); err != nil {
		return err
	}
	var key []byte
	if pos[1] == "-" {
		key, err = io.ReadAll(io.LimitReader(os.Stdin, maxSSHKeyBytes+1))
	} else {
		key, err = readKeyFile(pos[1])
	}
	if err != nil {
		return err
	}
	if len(key) > maxSSHKeyBytes {
		return usageErr{msg: "key file is too large"}
	}
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	body := map[string]string{"public_key": string(key)}
	var raw json.RawMessage
	if err := apiCall(cfg, http.MethodPost, sshKeysPath(pos[0]), body, &raw); err != nil {
		return err
	}
	if *asJSON {
		printJSON(stdout, raw)
		return nil
	}
	var k struct {
		Fingerprint string `json:"fingerprint"`
	}
	if err := json.Unmarshal(raw, &k); err != nil {
		return fmt.Errorf("unexpected server answer: %w", err)
	}
	fmt.Fprintf(stdout, "added key %s for %s\n", k.Fingerprint, pos[0])
	return nil
}

// readKeyFile reads a key file, refusing anything over the key size limit.
func readKeyFile(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, maxSSHKeyBytes+1))
}

// sshKeyList prints a user's keys.
func sshKeyList(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("forge ssh-key list", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print the server's JSON")
	pos, err := sshKeyArgs("forge ssh-key list", fs, args, 1)
	if err != nil {
		return err
	}
	if err := checkUserArg(pos[0]); err != nil {
		return err
	}
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	var raw json.RawMessage
	if err := apiCall(cfg, http.MethodGet, sshKeysPath(pos[0]), nil, &raw); err != nil {
		return err
	}
	if *asJSON {
		printJSON(stdout, raw)
		return nil
	}
	var keys []struct {
		ID          uint   `json:"id"`
		Type        string `json:"type"`
		Fingerprint string `json:"fingerprint"`
		CreatedAt   string `json:"created_at"`
	}
	if err := json.Unmarshal(raw, &keys); err != nil {
		return fmt.Errorf("unexpected server answer: %w", err)
	}
	tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tTYPE\tFINGERPRINT\tADDED")
	for _, k := range keys {
		fmt.Fprintf(tw, "%d\t%s\t%s\t%s\n", k.ID, k.Type, k.Fingerprint, k.CreatedAt)
	}
	return tw.Flush()
}

// sshKeyRemove deletes one key. The server allows it for the owner or an admin.
func sshKeyRemove(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("forge ssh-key remove", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print {\"removed\": ID} as JSON")
	pos, err := sshKeyArgs("forge ssh-key remove", fs, args, 2)
	if err != nil {
		return err
	}
	if err := checkUserArg(pos[0]); err != nil {
		return err
	}
	id, err := strconv.ParseUint(pos[1], 10, 63)
	if err != nil {
		return usageErr{msg: "key id must be a number"}
	}
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	path := sshKeysPath(pos[0]) + "/" + strconv.FormatUint(id, 10)
	if err := apiCall(cfg, http.MethodDelete, path, nil, nil); err != nil {
		return err
	}
	if *asJSON {
		fmt.Fprintf(stdout, "{\"removed\":%d}\n", id)
		return nil
	}
	fmt.Fprintf(stdout, "removed key %d from %s\n", id, pos[0])
	return nil
}

// sshKeyArgs parses the flags and the positional arguments of one command.
func sshKeyArgs(name string, fs *flag.FlagSet, args []string, want int) ([]string, error) {
	fs.SetOutput(io.Discard)
	pos, err := parseInterleaved(fs, args)
	if err != nil {
		return nil, usageErr{msg: name + ": " + err.Error()}
	}
	if len(pos) != want {
		return nil, usageErr{msg: fmt.Sprintf("%s takes %d arguments", name, want)}
	}
	return pos, nil
}

package iptraffic

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"
)

const ownershipComment = "payesh-owned:ip-traffic:v1"

var (
	ErrNftablesUnavailable = errors.New("nftables_unavailable")
	ErrNftablesUnsupported = errors.New("nftables_unsupported")
	ErrForeignTable        = errors.New("ip_traffic_foreign_table")
	ErrOwnedTableMissing   = errors.New("ip_traffic_owned_table_missing")
)

type CommandResult struct {
	Stdout []byte
	Stderr []byte
}

type CommandRunner interface {
	Run(context.Context, []string, []byte) (CommandResult, error)
}

type ExecRunner struct{ Path string }

func (r ExecRunner) Run(ctx context.Context, args []string, input []byte) (CommandResult, error) {
	path := r.Path
	if path == "" {
		path = "nft"
	}
	command := exec.CommandContext(ctx, path, args...)
	command.Stdin = bytes.NewReader(input)
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	err := command.Run()
	return CommandResult{Stdout: stdout.Bytes(), Stderr: stderr.Bytes()}, err
}

type NftBackend struct {
	Runner CommandRunner
	Now    func() time.Time
}

func (b NftBackend) runner() CommandRunner {
	if b.Runner != nil {
		return b.Runner
	}
	return ExecRunner{}
}

// Apply atomically replaces only Payesh's owned IP traffic table. It never
// flushes the host ruleset or touches any foreign table.
func (b NftBackend) Apply(ctx context.Context, targets []IPTarget, generation string) error {
	if runtime.GOOS != "linux" && b.Runner == nil {
		return ErrNftablesUnavailable
	}
	if len(targets) == 0 || len(targets) > MaxTargets {
		return errors.New("target count must be 1..32")
	}
	exists, owned, err := b.inspectOwnership(ctx)
	if err != nil {
		return err
	}
	if exists && !owned {
		return ErrForeignTable
	}
	script := renderRuleset(targets, generation, exists)
	result, err := b.runner().Run(ctx, []string{"--check", "-f", "-"}, script)
	if err != nil {
		if nftablesCommentsUnsupported(result) {
			return fmt.Errorf("%w: nftables userspace does not support ownership comments", ErrNftablesUnsupported)
		}
		return commandError("validate owned nftables rules", result, err)
	}
	result, err = b.runner().Run(ctx, []string{"-f", "-"}, script)
	if err != nil {
		return commandError("apply owned nftables rules", result, err)
	}
	return nil
}

func nftablesCommentsUnsupported(result CommandResult) bool {
	message := strings.ToLower(string(result.Stderr))
	return strings.Contains(message, "unexpected comment") ||
		(strings.Contains(message, "unknown keyword") && strings.Contains(message, "comment"))
}

func (b NftBackend) Remove(ctx context.Context) error {
	if runtime.GOOS != "linux" && b.Runner == nil {
		return ErrNftablesUnavailable
	}
	exists, owned, err := b.inspectOwnership(ctx)
	if err != nil {
		return err
	}
	if !exists {
		return nil
	}
	if !owned {
		return ErrForeignTable
	}
	result, err := b.runner().Run(ctx, []string{"delete", "table", "inet", OwnedTable}, nil)
	if err != nil {
		return commandError("remove owned nftables table", result, err)
	}
	return nil
}

func (b NftBackend) Snapshot(ctx context.Context) ([]Counter, error) {
	exists, owned, err := b.inspectOwnership(ctx)
	if err != nil {
		return nil, err
	}
	if !exists || !owned {
		if exists {
			return nil, ErrForeignTable
		}
		return nil, ErrOwnedTableMissing
	}
	result, err := b.runner().Run(ctx, []string{"--json", "list", "counters", "table", "inet", OwnedTable}, nil)
	if err != nil {
		return nil, commandError("read owned nftables counters", result, err)
	}
	now := time.Now().UTC()
	if b.Now != nil {
		now = b.Now().UTC()
	}
	counters, parseErr := parseCounters(result.Stdout, now)
	if parseErr == nil || !strings.Contains(parseErr.Error(), "lacks valid Payesh ownership metadata") {
		return counters, parseErr
	}
	// nftables 1.0.2 omits named-counter comments from JSON while preserving them in text mode.
	text, err := b.runner().Run(ctx, []string{"list", "counters", "table", "inet", OwnedTable}, nil)
	if err != nil {
		return nil, commandError("read owned nftables counter comments", text, err)
	}
	return parseTextCounters(text.Stdout, now)
}

func (b NftBackend) inspectOwnership(ctx context.Context) (bool, bool, error) {
	result, err := b.runner().Run(ctx, []string{"--json", "list", "table", "inet", OwnedTable}, nil)
	if err != nil {
		message := strings.ToLower(string(result.Stderr))
		if strings.Contains(message, "no such file") || strings.Contains(message, "does not exist") {
			return false, false, nil
		}
		return false, false, commandError("inspect nftables ownership", result, err)
	}
	var document struct {
		Nftables []map[string]json.RawMessage `json:"nftables"`
	}
	if err := json.Unmarshal(result.Stdout, &document); err != nil {
		return false, false, fmt.Errorf("decode nftables table: %w", err)
	}
	for _, item := range document.Nftables {
		var table struct {
			Family  string `json:"family"`
			Name    string `json:"name"`
			Comment string `json:"comment"`
		}
		if raw, ok := item["table"]; ok && json.Unmarshal(raw, &table) == nil && table.Family == "inet" && table.Name == OwnedTable {
			if table.Comment != "" {
				return true, table.Comment == ownershipComment, nil
			}
			text, textErr := b.runner().Run(ctx, []string{"list", "table", "inet", OwnedTable}, nil)
			if textErr != nil {
				return true, false, commandError("inspect nftables ownership comment", text, textErr)
			}
			return true, hasExactTableOwnershipComment(text.Stdout), nil
		}
	}
	return false, false, errors.New("nftables returned no requested table")
}

func hasExactTableOwnershipComment(output []byte) bool {
	for _, line := range strings.Split(string(output), "\n") {
		if strings.TrimSpace(line) == `comment "`+ownershipComment+`"` {
			return true
		}
	}
	return false
}

func renderRuleset(targets []IPTarget, generation string, replace bool) []byte {
	var output strings.Builder
	if replace {
		fmt.Fprintf(&output, "delete table inet %s\n", OwnedTable)
	}
	fmt.Fprintf(&output, "add table inet %s { comment %s; }\n", OwnedTable, strconv.Quote(ownershipComment))
	fmt.Fprintf(&output, "add chain inet %s payesh_input { type filter hook input priority filter; policy accept; }\n", OwnedTable)
	fmt.Fprintf(&output, "add chain inet %s payesh_output { type filter hook output priority filter; policy accept; }\n", OwnedTable)
	fmt.Fprintf(&output, "add chain inet %s payesh_forward { type filter hook forward priority filter; policy accept; }\n", OwnedTable)

	ordered := append([]IPTarget(nil), targets...)
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].IP < ordered[j].IP })

	for _, target := range ordered {
		rxName := counterName(target.IP, Inbound)
		txName := counterName(target.IP, Outbound)
		fmt.Fprintf(&output, "add counter inet %s %s { comment %s; }\n", OwnedTable, rxName, strconv.Quote(counterComment(generation, target.IP, Inbound)))
		fmt.Fprintf(&output, "add counter inet %s %s { comment %s; }\n", OwnedTable, txName, strconv.Quote(counterComment(generation, target.IP, Outbound)))
	}

	for _, target := range ordered {
		proto := "ip"
		if target.Family == "ipv6" {
			proto = "ip6"
		}
		rxName := counterName(target.IP, Inbound)
		txName := counterName(target.IP, Outbound)
		fmt.Fprintf(&output, "add rule inet %s payesh_input %s daddr %s counter name %s\n", OwnedTable, proto, target.IP, rxName)
		fmt.Fprintf(&output, "add rule inet %s payesh_output %s saddr %s counter name %s\n", OwnedTable, proto, target.IP, txName)
		fmt.Fprintf(&output, "add rule inet %s payesh_forward %s daddr %s counter name %s\n", OwnedTable, proto, target.IP, rxName)
		fmt.Fprintf(&output, "add rule inet %s payesh_forward %s saddr %s counter name %s\n", OwnedTable, proto, target.IP, txName)
	}
	return []byte(output.String())
}

func counterName(ip string, dir Direction) string {
	digest := sha256.Sum256([]byte(ip + "|" + string(dir)))
	suffix := "rx"
	if dir == Outbound {
		suffix = "tx"
	}
	return "ip_" + hex.EncodeToString(digest[:6]) + "_" + suffix
}

func counterComment(generation, ip string, dir Direction) string {
	return "payesh-ip-counter:" + generation + ":" + ip + ":" + string(dir)
}

func parseCounterComment(comment string) (generation, ip string, dir Direction, ok bool) {
	const prefix = "payesh-ip-counter:"
	if !strings.HasPrefix(comment, prefix) {
		return "", "", "", false
	}
	rest := strings.TrimPrefix(comment, prefix)
	// Format: <generation>:<ip>:<direction> where <ip> can contain ':' (IPv6).
	firstColon := strings.IndexByte(rest, ':')
	lastColon := strings.LastIndexByte(rest, ':')
	if firstColon <= 0 || lastColon <= firstColon+1 || lastColon >= len(rest)-1 {
		return "", "", "", false
	}
	generation = rest[:firstColon]
	ip = rest[firstColon+1 : lastColon]
	dir = Direction(rest[lastColon+1:])
	if dir != Inbound && dir != Outbound {
		return "", "", "", false
	}
	return generation, ip, dir, true
}

func parseCounters(data []byte, observedAt time.Time) ([]Counter, error) {
	var document struct {
		Nftables []map[string]json.RawMessage `json:"nftables"`
	}
	if err := json.Unmarshal(data, &document); err != nil {
		return nil, fmt.Errorf("decode nftables counters: %w", err)
	}
	result := make([]Counter, 0)
	seen := make(map[string]struct{})
	for _, item := range document.Nftables {
		var value struct {
			Packets uint64 `json:"packets"`
			Bytes   uint64 `json:"bytes"`
			Comment string `json:"comment"`
		}
		raw, ok := item["counter"]
		if !ok || json.Unmarshal(raw, &value) != nil {
			continue
		}
		generation, ip, dir, valid := parseCounterComment(value.Comment)
		if !valid {
			return nil, errors.New("nftables counter lacks valid Payesh ownership metadata")
		}
		key := ip + "|" + string(dir)
		if _, dup := seen[key]; dup {
			return nil, errors.New("nftables returned duplicate IP traffic counter")
		}
		seen[key] = struct{}{}
		result = append(result, Counter{
			IP:         ip,
			Direction:  dir,
			Bytes:      value.Bytes,
			Packets:    value.Packets,
			Generation: generation,
			ObservedAt: observedAt,
		})
	}
	sort.Slice(result, func(i, j int) bool {
		if result[i].IP != result[j].IP {
			return result[i].IP < result[j].IP
		}
		return result[i].Direction < result[j].Direction
	})
	return result, nil
}

func parseTextCounters(data []byte, observedAt time.Time) ([]Counter, error) {
	result := make([]Counter, 0)
	seen := make(map[string]struct{})
	scanner := bufio.NewScanner(bytes.NewReader(data))
	var currentComment string
	inCounter := false
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if strings.HasPrefix(line, "counter ") && strings.HasSuffix(line, "{") {
			inCounter = true
			currentComment = ""
			continue
		}
		if !inCounter {
			continue
		}
		if strings.HasPrefix(line, "comment ") {
			quoted := strings.TrimSpace(strings.TrimPrefix(line, "comment "))
			unquoted, err := strconv.Unquote(quoted)
			if err != nil {
				return nil, fmt.Errorf("invalid nftables counter comment: %w", err)
			}
			currentComment = unquoted
			continue
		}
		if strings.HasPrefix(line, "packets ") {
			fields := strings.Fields(line)
			if len(fields) != 4 || fields[0] != "packets" || fields[2] != "bytes" {
				return nil, errors.New("invalid nftables counter line")
			}
			packets, err := strconv.ParseUint(fields[1], 10, 64)
			if err != nil {
				return nil, fmt.Errorf("invalid nftables packet count: %w", err)
			}
			bytesCount, err := strconv.ParseUint(fields[3], 10, 64)
			if err != nil {
				return nil, fmt.Errorf("invalid nftables byte count: %w", err)
			}
			generation, ip, dir, valid := parseCounterComment(currentComment)
			if !valid {
				return nil, errors.New("nftables counter lacks valid Payesh ownership metadata")
			}
			key := ip + "|" + string(dir)
			if _, dup := seen[key]; dup {
				return nil, errors.New("nftables returned duplicate IP traffic counter")
			}
			seen[key] = struct{}{}
			result = append(result, Counter{
				IP:         ip,
				Direction:  dir,
				Bytes:      bytesCount,
				Packets:    packets,
				Generation: generation,
				ObservedAt: observedAt,
			})
			continue
		}
		if line == "}" {
			inCounter = false
			currentComment = ""
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	sort.Slice(result, func(i, j int) bool {
		if result[i].IP != result[j].IP {
			return result[i].IP < result[j].IP
		}
		return result[i].Direction < result[j].Direction
	})
	return result, nil
}

func commandError(action string, result CommandResult, err error) error {
	message := strings.TrimSpace(string(result.Stderr))
	if message == "" {
		message = strings.TrimSpace(string(result.Stdout))
	}
	if len(message) > 512 {
		message = message[:512]
	}
	if message == "" {
		return fmt.Errorf("%s: %w", action, err)
	}
	return fmt.Errorf("%s: %s: %w", action, message, err)
}

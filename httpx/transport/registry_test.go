//go:build unit

package transport

import (
	"encoding/csv"
	"maps"
	"net/netip"
	"os"
	"strings"
	"testing"
)

// registryBlocks returns the address blocks of a registry's snapshot that are
// in force, each with whether it is globally reachable. make
// egress-registry-check compares the snapshots with what IANA publishes.
func registryBlocks(t *testing.T, path string) map[netip.Prefix]bool {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	rows, err := csv.NewReader(file).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	column := map[string]int{}
	for i, name := range rows[0] {
		column[name] = i
	}
	for _, name := range []string{"Address Block", "Termination Date", "Globally Reachable"} {
		_, ok := column[name]
		if !ok {
			t.Fatalf("%s has no column %q", path, name)
		}
	}
	blocks := map[netip.Prefix]bool{}
	for _, row := range rows[1:] {
		if row[column["Termination Date"]] != "N/A" {
			continue
		}
		reachable := strings.HasPrefix(row[column["Globally Reachable"]], "True")
		for block := range strings.SplitSeq(row[column["Address Block"]], ",") {
			fields := strings.Fields(block) // a footnote can follow the block
			prefix, err := netip.ParsePrefix(fields[0])
			if err != nil {
				t.Fatalf("%s: %v", path, err)
			}
			blocks[prefix] = reachable
		}
	}
	return blocks
}

func TestAddressRulesMatchTheRegistries(t *testing.T) {
	// The blocks whose addresses carry an IPv4 address, judged by it.
	embedding := map[netip.Prefix]addressVerdict{
		netip.MustParsePrefix("64:ff9b::/96"): judgeNAT64,
		netip.MustParsePrefix("2002::/16"):    judge6to4,
	}
	// The address-space rules, which the special-purpose registries leave out.
	unlisted := map[netip.Prefix]bool{
		netip.MustParsePrefix("0.0.0.0/0"):   true,
		netip.MustParsePrefix("224.0.0.0/4"): true,
		netip.MustParsePrefix("::/0"):        true,
		netip.MustParsePrefix("2000::/3"):    true,
	}
	blocks := registryBlocks(t, "testdata/iana-ipv4-special-registry-1.csv")
	ipv6 := registryBlocks(t, "testdata/iana-ipv6-special-registry-1.csv")
	maps.Copy(blocks, ipv6)
	for prefix, reachable := range blocks {
		want, embeds := embedding[prefix]
		if !embeds && reachable {
			want = permitAddress
		}
		rule := addressRuleForBlock(prefix)
		if rule.verdict != want {
			t.Errorf("%s: the rule for %s gives verdict %d, want %d", prefix, rule.prefix, rule.verdict, want)
		}
	}
	for _, rule := range addressRules {
		_, listed := blocks[rule.prefix]
		if !listed && !unlisted[rule.prefix] {
			t.Errorf("the rule for %s has no block in force in either registry", rule.prefix)
		}
	}
}

// addressRuleForBlock returns the most specific rule that covers all of block.
func addressRuleForBlock(block netip.Prefix) addressRule {
	for _, rule := range addressRules {
		first := block.Addr()
		covers := rule.prefix.Bits() <= block.Bits() && rule.prefix.Contains(first)
		if covers {
			return rule
		}
	}
	return addressRule{}
}

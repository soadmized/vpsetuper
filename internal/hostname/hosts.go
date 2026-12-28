package hostname

import (
	"slices"
	"strings"

	"github.com/cockroachdb/errors"
)

const hostsLoopback = "127.0.1.1"

type hostsUpdate struct {
	staged string
	final  string
}

func updateHosts(input, oldStatic, oldCurrent, target string) (hostsUpdate, error) {
	var lines []string
	if input != "" {
		lines = strings.Split(strings.TrimSuffix(input, "\n"), "\n")
	}

	short := shortName(target)

	desired := []string{target}

	if short != target {
		desired = append(desired, short)
	}

	names := map[string]bool{target: true, short: true}

	for _, old := range []string{oldStatic, oldCurrent} {
		if old != "" {
			old = strings.ToLower(old)
			names[old], names[shortName(old)] = true, true
		}
	}

	match, err := findHostsEntry(lines, names, target, short)
	if err != nil {
		return hostsUpdate{}, err
	}

	if match == -1 {
		lines = append(lines, hostsLoopback+"\t"+strings.Join(desired, " "))

		text := strings.Join(lines, "\n") + "\n"

		return hostsUpdate{staged: text, final: text}, nil
	}

	original := lines[match]
	lines[match] = replaceHostsEntry(original, map[string]bool{target: true, short: true}, desired)
	staged := strings.Join(lines, "\n") + "\n"

	lines[match] = replaceHostsEntry(original, names, desired)

	return hostsUpdate{staged: staged, final: strings.Join(lines, "\n") + "\n"}, nil
}

func findHostsEntry(lines []string, names map[string]bool, target, short string) (int, error) {
	match := -1

	for i, line := range lines {
		body, _, _ := strings.Cut(line, "#")

		fields := strings.Fields(body)
		if len(fields) < 2 {
			continue
		}

		aliases := fields[1:]
		if !slices.ContainsFunc(aliases, func(alias string) bool { return names[strings.ToLower(alias)] }) {
			continue
		}

		if fields[0] != hostsLoopback {
			for _, alias := range aliases {
				if strings.EqualFold(alias, target) || strings.EqualFold(alias, short) {
					return -1, errors.Errorf("/etc/hosts line %d already maps %s to %s", i+1, alias, fields[0])
				}
			}

			continue
		}

		if match != -1 {
			return -1, errors.Errorf("multiple hostname entries at /etc/hosts lines %d and %d", match+1, i+1)
		}

		match = i
	}

	return match, nil
}

func replaceHostsEntry(line string, names map[string]bool, desired []string) string {
	body, comment, hasComment := strings.Cut(line, "#")
	aliases := strings.Fields(body)[1:]

	updated := append([]string(nil), desired...)

	for _, alias := range aliases {
		if !names[strings.ToLower(alias)] {
			updated = append(updated, alias)
		}
	}

	if slices.Equal(aliases, updated) {
		return line
	}

	result := hostsLoopback + "\t" + strings.Join(updated, " ")
	if hasComment {
		result += "\t#" + comment
	}

	return result
}

func shortName(name string) string {
	short, _, _ := strings.Cut(name, ".")

	return short
}

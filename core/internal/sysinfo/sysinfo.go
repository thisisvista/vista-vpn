// Package sysinfo names the operating system the core runs on for diagnostic
// logs. It deliberately collects no person or machine-name information.
package sysinfo

import (
	"bufio"
	"strings"
)

func OS() string { return describe() }

func osReleaseName(data string) string {
	values := map[string]string{}
	scanner := bufio.NewScanner(strings.NewReader(data))
	for scanner.Scan() {
		key, value, ok := strings.Cut(strings.TrimSpace(scanner.Text()), "=")
		if !ok || strings.HasPrefix(key, "#") { continue }
		values[key] = strings.Trim(value, `"' `)
	}
	if name := values["PRETTY_NAME"]; name != "" { return name }
	return strings.TrimSpace(values["NAME"] + " " + values["VERSION_ID"])
}

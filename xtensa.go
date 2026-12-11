package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

func findBinutil(name string) string {
	prefix := os.Getenv("XTENSA_TOOL_PREFIX")
	if prefix == "" {
		prefix = "xtensa-esp32s3-elf-"
	}
	exe := prefix + name
	if found, err := exec.LookPath(exe); err == nil {
		return found
	}
	home, _ := os.UserHomeDir()
	dirs := []string{os.Getenv("XTENSA_TOOLCHAIN_DIR"), "/opt/xtensa-esp-elf/bin"}
	for _, root := range []string{filepath.Join(home, ".espressif"), os.Getenv("IDF_TOOLS_PATH"), "/opt/esp-idf"} {
		if root == "" {
			continue
		}
		matches, _ := filepath.Glob(filepath.Join(root, "tools", "xtensa-esp-elf", "*", "xtensa-esp-elf", "bin"))
		dirs = append(dirs, matches...)
	}
	for _, dir := range dirs {
		if dir == "" {
			continue
		}
		path, err := filepath.Abs(filepath.Join(dir, exe))
		if err != nil {
			continue
		}
		if found, err := exec.LookPath(path); err == nil {
			return found
		}
	}
	return ""
}

func runBinutil(ctx context.Context, dir, program string, args ...string) (string, string, int) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, program, args...)
	cmd.Dir = dir
	var out, stderr strings.Builder
	cmd.Stdout = &out
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err == nil {
		return out.String(), stderr.String(), 0
	}
	if exit, ok := err.(*exec.ExitError); ok {
		return out.String(), stderr.String(), exit.ExitCode()
	}
	return out.String(), strings.TrimSpace(stderr.String() + "\n" + err.Error()), -1
}

var assemblerInfo = sync.OnceValues(func() (object, error) {
	as, dis := findBinutil("as"), findBinutil("objdump")
	result := object{"assembler": nil, "objdump": nil, "version": nil, "available": false}
	if dis != "" {
		result["objdump"] = dis
	}
	if as != "" {
		result["assembler"] = as
		out, problem, code := runBinutil(context.Background(), "", as, "--version")
		if code == 0 {
			v, _, _ := strings.Cut(out, "\n")
			result["version"], result["available"] = strings.TrimSpace(v), true
		} else {
			result["version"] = "<version probe failed: " + strings.TrimSpace(problem) + ">"
		}
	}
	if !yes(result, "available", false) {
		result["hint"] = "No working Espressif assembler found. Source the ESP-IDF environment or set XTENSA_TOOLCHAIN_DIR."
	}
	return result, nil
})

func assemblerStatus(_ context.Context) object {
	result, _ := assemblerInfo()
	return result
}

var asmLine = regexp.MustCompile(`^(?:(?:[A-Za-z_.$][A-Za-z0-9_.$]*|[0-9]+):[ \t]*)?(?:[A-Za-z.][A-Za-z0-9_.]*(?:[ \t]+[A-Za-z0-9_$.,()@% \t+-]+)?)?$`)
var listing = regexp.MustCompile(`^\s*(\d+)(?:\s+([0-9a-f]{4,8}))?(?:\s+([0-9A-F]{2,16}))?\s*$`)
var nonHexSeparators = regexp.MustCompile(`[\s_]`)
var hexWord = regexp.MustCompile(`^[0-9a-f]{2,16}$`)
var disassemblyZero = regexp.MustCompile(`^[ \t]*0:\t`)

func safeAssembly(source string) bool {
	if len(source) > 16000 {
		return false
	}
	directives := map[string]bool{".text": true, ".align": true, ".balign": true, ".p2align": true, ".global": true, ".globl": true,
		".type": true, ".size": true, ".byte": true, ".short": true, ".word": true, ".long": true, ".literal": true}
	for _, line := range strings.Split(source, "\n") {
		line, _, _ = strings.Cut(strings.TrimSpace(line), "#")
		line, _, _ = strings.Cut(line, "//")
		line = strings.TrimSpace(line)
		if !asmLine.MatchString(line) {
			return false
		}
		if _, suffix, ok := strings.Cut(line, ":"); ok {
			line = strings.TrimSpace(suffix)
		}
		if !strings.HasPrefix(line, ".") {
			continue
		}
		if !directives[strings.Fields(line)[0]] {
			return false
		}
		// Keep alignment directives from allocating huge sections.
		if strings.HasPrefix(line, ".align") || strings.HasPrefix(line, ".balign") || strings.HasPrefix(line, ".p2align") {
			fields := strings.Fields(line)
			if len(fields) != 2 {
				return false
			}
			n, err := strconv.ParseUint(fields[1], 0, 8)
			if err != nil || n > 16 {
				return false
			}
		}
	}
	return true
}

func reversedBytes(hex string) string {
	var b strings.Builder
	for i := len(hex); i >= 2; i -= 2 {
		b.WriteString(hex[i-2 : i])
	}
	return strings.ToLower(b.String())
}

func assemble(ctx context.Context, source string, raw bool) object {
	status := assemblerStatus(ctx)
	out := object{"accepted": false, "assembler": status["assembler"], "version": status["version"]}
	if !safeAssembly(source) {
		out["error"] = "unsupported_assembly"
		out["errors"] = []string{"Use instructions, labels and bounded basic assembler directives."}
		return out
	}
	td, err := os.MkdirTemp("", "esp32s3-mcp-")
	if err != nil {
		out["error"] = err.Error()
		return out
	}
	defer os.RemoveAll(td)
	body := source
	if !raw {
		body = "    .text\n    .align 4\n    .global __check_asm\n__check_asm:\n    entry a1, 32\n" + strings.TrimRight(source, "\n") + "\n    retw.n\n"
	}
	if err := os.WriteFile(filepath.Join(td, "snippet.S"), []byte(body), 0600); err != nil {
		out["error"] = err.Error()
		return out
	}
	list, stderr, code := runBinutil(ctx, td, str(status, "assembler"), "-al", "-o", "snippet.o", "snippet.S")
	out["accepted"], out["returncode"] = code == 0, code
	if code != 0 {
		out["stderr"] = strings.TrimSpace(stderr)
		errors := []string{}
		for _, line := range strings.Split(stderr, "\n") {
			if strings.Contains(line, "Error") || strings.Contains(line, "Warning") {
				errors = append(errors, strings.TrimRight(line, "\r"))
			}
		}
		out["errors"] = errors
		return out
	}
	full, encoded := []object{}, []object{}
	for _, line := range strings.Split(list, "\n") {
		head, text, ok := strings.Cut(line, "\t")
		if !ok {
			continue
		}
		fields := listing.FindStringSubmatch(head)
		if len(fields) == 0 || fields[3] == "" {
			continue
		}
		n, _ := strconv.Atoi(fields[1])
		item := object{"line": n, "address": nil, "bytes_memory": strings.ToLower(fields[3]), "word": reversedBytes(fields[3]), "source": strings.TrimSpace(text)}
		if fields[2] != "" {
			item["address"] = "0x" + fields[2]
		}
		full = append(full, item)
		if !strings.HasPrefix(str(item, "source"), "entry ") && !strings.HasPrefix(str(item, "source"), "retw") {
			encoded = append(encoded, item)
		}
	}
	out["instructions"], out["body_instructions"] = full, encoded
	return out
}

func decode(ctx context.Context, input string) object {
	word := strings.ToLower(nonHexSeparators.ReplaceAllString(input, ""))
	if !hexWord.MatchString(word) || len(word)%2 != 0 {
		return object{"error": "not_a_hex_word", "input": input}
	}
	info := assemblerStatus(ctx)
	if str(info, "objdump") == "" {
		return object{"error": "objdump_missing", "word": word}
	}
	td, err := os.MkdirTemp("", "esp32s3-decode-")
	if err != nil {
		return object{"error": err.Error()}
	}
	defer os.RemoveAll(td)
	order := reversedBytes(word)
	var bytes []string
	for i := 0; i < len(order); i += 2 {
		bytes = append(bytes, "0x"+order[i:i+2])
	}
	source := fmt.Sprintf(".text\n.align 4\n.global __decoded\n__decoded:\n.byte %s\n", strings.Join(bytes, ","))
	if err := os.WriteFile(filepath.Join(td, "d.S"), []byte(source), 0600); err != nil {
		return object{"error": err.Error()}
	}
	_, stderr, code := runBinutil(ctx, td, str(info, "assembler"), "-o", "d.o", "d.S")
	if code != 0 {
		return object{"word": word, "error": "assembler_rejected", "stderr": strings.TrimSpace(stderr)}
	}
	list, stderr, code := runBinutil(ctx, td, str(info, "objdump"), "-d", "--no-show-raw-insn", "d.o")
	if code != 0 {
		return object{"word": word, "error": "disassembler_failed", "stderr": strings.TrimSpace(stderr)}
	}
	result := object{"word": word, "bytes_memory": order, "disassembly": nil, "objdump": info["objdump"]}
	for _, line := range strings.Split(list, "\n") {
		if loc := disassemblyZero.FindStringIndex(line); loc != nil {
			result["disassembly"] = strings.TrimSpace(line[loc[1]:])
			break
		}
	}
	return result
}

func (s *service) assemblerTool(ctx context.Context, tool string, a object) object {
	status := assemblerStatus(ctx)
	if tool == "toolchain_status" {
		return status
	}
	if !yes(status, "available", false) {
		r := clone(status)
		r["error"] = "toolchain_missing"
		return r
	}
	switch tool {
	case "decode_instruction":
		return decode(ctx, str(a, "word"))
	case "check_asm":
		r := assemble(ctx, str(a, "snippet"), yes(a, "raw", false))
		expected := stringsOf(a, "expected_words")
		if len(expected) > 0 {
			encoded, _ := r["body_instructions"].([]object)
			checks := []object{}
			all := true
			for i, want := range expected {
				var actual, source any
				ok := false
				if i < len(encoded) {
					actual, source = encoded[i]["word"], encoded[i]["source"]
					ok = strings.TrimLeft(strings.ToLower(want), "0x") == str(encoded[i], "word")
				}
				checks = append(checks, object{"expected": want, "actual": actual, "assembly_source": source, "match": ok})
				all = all && ok
			}
			r["expected_word_checks"], r["all_expected_matched"] = checks, all
		}
		return r
	default:
		name := query(a, "name")
		row := obj(obj(s.meta["encodings"])[name])
		if row == nil {
			near := []string{}
			for _, instruction := range s.instructions {
				if k := str(instruction, "name"); strings.Contains(k, name) && len(near) < 8 {
					near = append(near, k)
				}
			}
			return object{"found": false, "query": a["name"], "near_matches": near}
		}
		result := clone(row)
		result["found"] = true
		delete(result, "samples")
		if result["status"] != nil {
			return result
		}
		comparisons := []object{}
		all := true
		for _, sample := range rows(row, "samples") {
			line := str(sample, "assembly")
			assembled := assemble(ctx, line, false)
			if !yes(assembled, "accepted", false) {
				result["status"], result["assembly"], result["stderr"], result["errors"] = "assembler_rejected", line, assembled["stderr"], assembled["errors"]
				return result
			}
			instructions, _ := assembled["body_instructions"].([]object)
			if len(instructions) != 1 {
				encoded := []string{}
				for _, i := range instructions {
					encoded = append(encoded, str(i, "source"))
				}
				result["status"], result["assembly"], result["encoded"], result["note"] = "unexpected_instruction_count", line, encoded, "the assembler emitted more or fewer than one instruction for this line"
				return result
			}
			actual := str(instructions[0], "word")
			n, _ := strconv.ParseUint(actual, 16, 64)
			manualBits, bits := str(sample, "manual_bits"), fmt.Sprintf("%0*b", 4*len(actual), n)
			diff := []int{}
			widthMatch := len(manualBits) == len(bits)
			if widthMatch {
				for i := range len(bits) {
					if bits[i] != manualBits[i] && len(diff) < 16 {
						diff = append(diff, len(bits)-1-i)
					}
				}
			}
			match := widthMatch && len(diff) == 0
			all = all && match
			r := clone(sample)
			r["match"], r["toolchain_word"], r["toolchain_bits"], r["bit_width_manual"], r["bit_width_toolchain"] = match, actual, bits, len(manualBits), len(bits)
			r["differing_bit_indexes_from_lsb"], r["encoded_mnemonic"], r["note"] = diff, instructions[0]["source"], nil
			if !widthMatch {
				r["note"] = fmt.Sprintf("the diagram's fields add up to %d bits; this instruction is %d bits wide, so the extracted diagram is missing or duplicating part of a field", len(manualBits), len(bits))
			}
			comparisons = append(comparisons, r)
		}
		result["status"], result["comparisons"] = "mismatch", comparisons
		if all {
			result["status"] = "match"
		}
		return result
	}
}

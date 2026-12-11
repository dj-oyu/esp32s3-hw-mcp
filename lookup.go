package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

func norm(input string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, strings.ToUpper(input))
}

func trimLimit(n, length int) int {
	if n < 0 {
		return max(0, length+n)
	}
	return min(n, length)
}

func (s *service) lookup(tool string, a object) object {
	name := str(a, "name")
	switch tool {
	case "list_peripherals":
		q := query(a, "target")
		hits := []object{}
		for _, r := range rows(s.meta, "peripherals") {
			if containsUpper(str(r, "target"), q) {
				hits = append(hits, r)
			}
		}
		return object{"count": len(hits), "peripherals": hits}
	case "get_instruction":
		q := query(a, "name")
		hits := []object{}
		for _, i := range s.instructions {
			k := str(i, "name")
			if k == q {
				hits = []object{i}
				break
			}
			if strings.Contains(k, q) {
				hits = append(hits, i)
			}
		}
		if len(hits) != 1 || str(hits[0], "name") != q {
			hits = hits[:trimLimit(num(a, "limit", 5), len(hits))]
		}
		if len(hits) == 0 {
			return object{"found": false, "query": name, "hint": "PIE instructions are named EE.<MNEMONIC>[.<SUFFIX>], e.g. EE.VMULAS.S16.QACC."}
		}
		out := []object{}
		for _, i := range hits {
			r := selectKeys(i, "name", "instruction_word", "assembler_syntax", "description", "operation")
			r["citation"] = s.cite(num(i, "source_page", 0), fmt.Sprintf("1.8 %s (functional description)", i["name"]))
			out = append(out, r)
		}
		return object{"found": true, "count": len(out), "instructions": out}
	case "get_register":
		q := norm(name)
		partial, exact := []object{}, []object{}
		if q != "" {
			aliases := []object{}
			for _, r := range s.registers {
				n := norm(str(r, "name"))
				if n == q {
					exact = append(exact, r)
				}
				if n == norm(name+"_REG") {
					aliases = append(aliases, r)
				}
				if strings.Contains(n, q) {
					partial = append(partial, r)
				}
			}
			if len(exact) == 0 && !strings.HasSuffix(name, "_REG") {
				exact = aliases
			}
		}
		out := []object{}
		seen := map[string]bool{}
		for _, r := range append(exact, partial...) {
			key := str(r, "name")
			if seen[key] {
				continue
			}
			seen[key] = true
			item := selectKeys(r, "name", "offset", "offset_expr", "offset_is_parameterised", "address_is_absolute", "access", "description", "group", "section", "chapter")
			item["citation"] = s.cite(num(r, "source_page", 0), str(r, "section")+" — "+key)
			if yes(r, "address_is_absolute", false) {
				item["address_note"] = "This chapter prints the full address (not an offset from a peripheral base)."
			} else if yes(a, "include_base_guess", false) {
				item["base_guess"] = s.baseGuess(key)
			}
			out = append(out, item)
			if len(out) >= num(a, "limit", 10) {
				break
			}
		}
		if len(out) == 0 {
			return object{"found": false, "query": name, "hint": "Register names end in _REG, e.g. GDMA_IN_CONF0_CH0_REG. Use list_registers(prefix=...) to browse a peripheral."}
		}
		return object{"found": true, "count": len(out), "registers": out}
	default:
		prefix, chapter := norm(str(a, "prefix")), num(a, "chapter", 0)
		section, group := strings.ToUpper(strings.Join(strings.Fields(str(a, "section")), " ")), query(a, "group")
		hits, out, sections := []object{}, []object{}, []string{}
		unique := map[string]bool{}
		for _, r := range s.registers {
			if !strings.HasPrefix(norm(str(r, "name")), prefix) || (chapter != 0 && chapter != num(r, "chapter", 0)) ||
				!containsUpper(str(r, "section"), section) || !containsUpper(str(r, "group"), group) {
				continue
			}
			hits = append(hits, r)
			k := str(r, "section")
			if !unique[k] {
				unique[k] = true
				sections = append(sections, k)
			}
		}
		sort.Strings(sections)
		offset := num(a, "offset", 0)
		from, to := trimLimit(offset, len(hits)), trimLimit(offset+min(200, max(1, num(a, "limit", 50))), len(hits))
		for _, r := range hits[from:max(from, to)] {
			p := selectKeys(r, "name", "offset", "offset_expr", "access", "group", "section")
			p["page"] = r["source_page"]
			out = append(out, p)
		}
		return object{"total_matching": len(hits), "returned": len(out), "offset": offset, "sections": sections, "registers": out}
	}
}

func (s *service) baseGuess(name string) any {
	family, _, _ := strings.Cut(name, "_")
	matches := []object{}
	for _, r := range rows(s.meta, "peripherals") {
		target := str(r, "target")
		if target != "" && !strings.EqualFold(target, "reserved") && strings.Contains(norm(target), family) {
			matches = append(matches, r)
		}
	}
	if len(matches) == 0 {
		return nil
	}
	v := matches[0]
	candidates := []string{}
	for _, other := range matches[1:min(4, len(matches))] {
		candidates = append(candidates, str(other, "target"))
	}
	return object{"matched_peripheral": v["target"], "low_address": v["low_address"], "high_address": v["high_address"],
		"citation": v["citation"], "confidence": "heuristic (register-name prefix matched to a target in Table 4.3-3)",
		"other_candidates": candidates}
}

func cachePath() string {
	if root := strings.TrimSpace(os.Getenv("ESP32S3_CACHE_DIR")); root != "" {
		return root
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".cache", "esp32s3-hw-mcp")
}

func directoryRoot(role, env string, paths ...string) object {
	result := object{"path": paths[len(paths)-1], "source": "missing", "exists": false, "how": "nothing found -- see searched"}
	var candidates []object
	if configured := strings.TrimSpace(os.Getenv(env)); configured != "" {
		candidates = append(candidates, object{"source": "env", "path": configured})
	}
	for i, p := range paths {
		kind := "repo"
		if i > 0 {
			kind = "cache"
		}
		candidates = append(candidates, object{"source": kind, "path": p})
	}
	for _, c := range candidates {
		stat, err := os.Stat(str(c, "path"))
		ok := err == nil && (stat.IsDir() || role == "sibling_doc")
		c["exists"] = ok
		if ok && !yes(result, "exists", false) {
			result["path"], result["source"], result["exists"] = c["path"], c["source"], true
			how := map[string]string{"env": "set by the environment", "repo": "the local checkout", "cache": "built on demand by --fetch-corpus"}
			result["how"] = how[str(c, "source")]
		}
	}
	result["searched"] = candidates
	return result
}

func roots() object {
	cwd, _ := os.Getwd()
	return object{
		"data": object{"path": "embedded:data", "source": "embedded", "exists": true, "how": "inside the Go binary",
			"searched": []object{{"source": "embedded", "path": "embedded:data", "exists": true}}},
		"corpus":      directoryRoot("corpus", "ESP32S3_CORPUS_DIR", filepath.Join(cwd, "corpus"), filepath.Join(cachePath(), "corpus")),
		"sources":     directoryRoot("sources", "ESP32S3_SOURCES_DIR", filepath.Join(cwd, "sources"), filepath.Join(cachePath(), "sources")),
		"sibling_doc": directoryRoot("sibling_doc", "ESP32S3_POCKETJS_DOC", filepath.Join(filepath.Dir(cwd), "cardputer-adv-pocketjs", "docs", "pie-simd.md")),
	}
}

func corpusPath() string {
	return filepath.Join(str(obj(roots()["corpus"]), "path"), "trm-s3", "pages.jsonl")
}

func scanPages(ctx context.Context, path string, visit func(object) bool) (int, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	scan := bufio.NewScanner(f)
	scan.Buffer(make([]byte, 64<<10), 2<<20)
	count := 0
	for scan.Scan() {
		if ctx.Err() != nil {
			return count, ctx.Err()
		}
		if visit == nil {
			if strings.TrimSpace(scan.Text()) != "" {
				count++
			}
			continue
		}
		var row object
		if err := json.Unmarshal(scan.Bytes(), &row); err != nil {
			return count, err
		}
		count++
		if !visit(row) {
			break
		}
	}
	return count, scan.Err()
}

func (s *service) corpus(ctx context.Context, tool string, a object) object {
	q := str(a, "query")
	needle, contextChars := strings.ToLower(q), num(a, "context_chars", 160)
	hits := []object{}
	total := 0
	wantPage := num(a, "page", 0)
	var found object
	seen, err := scanPages(ctx, corpusPath(), func(row object) bool {
		page := num(row, "pdf_page", 0)
		body := str(row, "text")
		if tool == "get_page" {
			if page == wantPage {
				found = object{"page": page, "text": body, "citation": s.cite(page, "")}
				return false
			}
			return true
		}
		lowerBody := strings.ToLower(body)
		i := strings.Index(lowerBody, needle)
		if i < 0 {
			return true
		}
		total++
		if len(hits) < num(a, "limit", 10) {
			runes := []rune(body)
			index := len([]rune(lowerBody[:i]))
			start, end := min(len(runes), max(0, index-contextChars/2)), min(len(runes), index+contextChars/2)
			hits = append(hits, object{"page": page, "excerpt": strings.Join(strings.Fields(string(runes[start:max(start, end)])), " "),
				"citation": s.cite(page, fmt.Sprintf("match for '%s'", q))})
		}
		return true
	})
	if os.IsNotExist(err) {
		return object{"error": "corpus_missing", "hint": s.meta["corpus_hint"]}
	}
	if err != nil {
		return object{"error": "corpus_unreadable", "detail": err.Error()}
	}
	if tool == "get_page" {
		if found != nil {
			return found
		}
		return object{"error": "page_out_of_range", "pages": seen}
	}
	return object{"query": q, "pages_with_match": total, "returned": len(hits), "hits": hits}
}

func (s *service) registry(ctx context.Context, counts bool) object {
	base := obj(s.meta["registry"])
	r := roots()
	missing, artifacts := []string{}, []object{}
	shipped, present := 0, 0
	for _, spec := range rows(base, "artifacts") {
		a := clone(spec)
		kind, role := str(a, "route_kind"), str(a, "root")
		ok := true
		if role == "data" {
			name := "data/" + str(a, "relpath")
			data, e := embedded.ReadFile(name)
			ok = e == nil
			if ok {
				a["bytes"] = len(data)
			}
			a["file"] = "embedded:" + name
		} else if kind == "external_tool" {
			ok = yes(assemblerStatus(ctx), "available", false)
			a["file"] = "Espressif binutils on PATH or under ~/.espressif"
		} else if role != "" {
			root := obj(r[role])
			path := filepath.Join(str(root, "path"), filepath.FromSlash(strings.ReplaceAll(str(a, "relpath"), "\\", "/")))
			info, e := os.Stat(path)
			ok = e == nil
			a["file"] = path
			if ok && !info.IsDir() {
				a["bytes"] = info.Size()
				if counts && role == "corpus" {
					count, e := scanPages(ctx, path, nil)
					if e == nil {
						a["records"], a["records_unit"] = count, a["unit"]
					}
				}
			} else if ok && yes(a, "artifact_is_root", false) {
				dir, e := os.ReadDir(path)
				ok = e == nil && len(dir) > 0
			}
		}
		if !counts {
			delete(a, "records")
			delete(a, "records_unit")
			delete(a, "records_error")
		}
		for _, key := range []string{"root", "relpath", "artifact_is_root", "unit"} {
			delete(a, key)
		}
		a["present"] = ok
		if ok {
			present++
		} else if yes(a, "required", false) {
			missing = append(missing, str(a, "id"))
		}
		if yes(a, "shipped_in_wheel", false) {
			shipped++
		}
		artifacts = append(artifacts, a)
	}
	summary := clone(obj(base["summary"]))
	summary["present"], summary["missing_required"], summary["shipped_in_wheel"] = present, missing, shipped
	return object{"roots": r, "layers": base["layers"], "artifacts": artifacts, "summary": summary, "how_to_read": base["how_to_read"]}
}

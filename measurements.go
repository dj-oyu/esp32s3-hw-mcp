package main

import (
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"
)

func mnemonic(text string) string {
	if fields := strings.Fields(strings.ToUpper(text)); len(fields) > 0 {
		return fields[0]
	}
	return ""
}

var stageKeys = []string{"operands_use", "operands_def", "special_regs_use", "special_regs_def"}

func matchInstructions(o object, q string, keys ...string) bool {
	for _, key := range keys {
		for _, instruction := range stringsOf(o, key) {
			if containsUpper(instruction, q) {
				return true
			}
		}
	}
	return false
}

func (s *service) matchingInterlock(producer, consumer string) object {
	var fallback object
	for _, v := range rows(obj(s.meta["timing"]), "interlocks") {
		p, c := stringsOf(v, "producer"), stringsOf(v, "consumer")
		if len(p) == 0 || mnemonic(p[len(p)-1]) != producer {
			continue
		}
		for _, i := range c {
			if mnemonic(i) == consumer {
				if str(v, "confound") == "" {
					return v
				}
				if fallback == nil {
					fallback = v
				}
				break
			}
		}
	}
	return fallback
}

func stageMap(record object, keys ...string) map[string]int {
	out := map[string]int{}
	for _, key := range keys {
		for _, o := range rows(record, key) {
			reg, stage := str(o, "reg"), num(o, "stage", 0)
			if reg != "" && stage != 0 {
				out[reg] = stage
			}
		}
	}
	return out
}

func (s *service) pipeline(name string, partial bool) object {
	for _, row := range s.pipelines {
		if str(row, "instruction") == name {
			return row
		}
	}
	if partial {
		for _, row := range s.pipelines {
			if strings.Contains(str(row, "instruction"), name) {
				return row
			}
		}
	}
	return nil
}

func (s *service) pipelineTool(tool string, a object) object {
	if tool == "instruction_pipeline" {
		q := query(a, "name")
		actual := s.pipeline(q, true)
		example := obj(s.meta["pipeline_example"])
		interlocks, measured := []object{}, []object{}
		timing := obj(s.meta["timing"])
		if q != "" && yes(timing, "valid", false) {
			for _, row := range rows(timing, "derived") {
				if containsUpper(str(row, "instruction"), q) {
					out := selectKeys(row, "instruction", "attribute", "stage", "basis", "citation")
					out["provenance"] = object{"kind": "measured_on_hardware", "log": obj(timing["provenance"])["log"]}
					measured = append(measured, out)
				}
			}
			for _, row := range rows(timing, "interlocks") {
				if matchInstructions(row, q, "producer", "consumer") {
					interlocks = append(interlocks, row)
				}
			}
		}
		result := object{}
		if actual == nil {
			prefix, _, _ := strings.Cut(str(obj(s.meta["pipeline_missing"]), "hint"), " A run")
			result = object{"found": false, "query": a["name"], "hint": prefix}
			if len(measured) > 0 {
				result["hint"] = obj(s.meta["pipeline_missing"])["hint"]
			}
		} else {
			result = selectKeys(actual, "instruction")
			result["found"], result["stage_meaning"], result["hazard_rules"] = true, s.meta["stages"], example["hazard_rules"]
			cells := object{}
			for _, key := range stageKeys {
				result[key], cells[key] = actual[key], actual[key+"_text"]
			}
			result["raw_cells"] = cells
			result["citation"] = s.cite(num(actual, "source_page", 0), "Table 1.7-2 Extended Instruction Pipeline Stages")
		}
		if len(measured) > 0 {
			result["measured"] = measured
		}
		if len(interlocks) > 0 {
			result["measured_interlocks"] = interlocks
			if actual != nil {
				result["measured_interlocks_note"] = example["measured_interlocks_note"]
			}
		}
		return result
	}
	names := []string{}
	records := []object{}
	missing := []string{}
	known := map[string]bool{}
	for _, r := range s.instructions {
		known[str(r, "name")] = true
	}
	for _, line := range stringsOf(a, "instructions") {
		name := mnemonic(line)
		if name == "" {
			continue
		}
		names = append(names, name)
		entry := object{"instruction": name, "status": "ok"}
		if row := s.pipeline(name, false); row != nil {
			for _, k := range stageKeys {
				entry[k] = row[k]
			}
			entry["citation"] = s.cite(num(row, "source_page", 0), "Table 1.7-2 row for "+name)
		} else if known[name] {
			entry["status"] = "no_primary_source"
			entry["note"] = "Table 1.7-2 does not list this instruction, so its operand staging has no primary source and it is excluded from the cycle estimate."
			entry["citation"] = s.cite(301, "1.8.218-1.8.220 (LD.QR/ST.QR/MV.QR, p301-303)")
			missing = append(missing, name+": absent from Table 1.7-2")
		} else {
			entry["status"] = "not_a_pie_instruction"
			if strings.HasPrefix(name, "EE.") {
				entry["status"] = "not_in_table"
			}
			entry["note"] = "Not a PIE extended instruction, so the TRM gives no staging for it; its own timing is not modelled here (the TRM does not define the base Xtensa ISA)."
			missing = append(missing, name+": not a PIE instruction")
		}
		records = append(records, entry)
	}
	if len(names) == 0 {
		return object{"error": "empty_sequence"}
	}
	pairs, measured := []object{}, []object{}
	contradictions := []string{}
	total := 0
	for i := 1; i < len(names); i++ {
		left, right := records[i-1], records[i]
		pair := object{"from": names[i-1], "to": names[i], "stall_cycles": nil}
		if left["operands_use"] == nil || right["operands_use"] == nil {
			pair["reason"] = "one of the two has no tabulated staging"
			pairs = append(pairs, pair)
			continue
		}
		defs, uses := stageMap(left, "operands_def", "special_regs_def"), stageMap(right, "operands_use", "special_regs_use")
		conflicts := []object{}
		stall := 0
		for register, def := range defs {
			if use, ok := uses[register]; ok {
				cycles := max(0, def-use)
				stall = max(stall, cycles)
				conflicts = append(conflicts, object{"register": register, "producer_def_stage": def, "consumer_use_stage": use,
					"min_issue_distance": max(0, def-use+1), "stall_cycles": cycles})
			}
		}
		sort.Slice(conflicts, func(i, j int) bool {
			a, b := num(conflicts[i], "stall_cycles", 0), num(conflicts[j], "stall_cycles", 0)
			if a != b {
				return a > b
			}
			return str(conflicts[i], "register") < str(conflicts[j], "register")
		})
		if yes(a, "include_pairs", true) {
			pair["conflicts"] = conflicts
		}
		total += stall
		pair["stall_cycles"] = stall
		if v := s.matchingInterlock(names[i-1], names[i]); v != nil {
			interlock := clone(v)
			verdict := "agrees"
			offset := decimal(v, "measured_stall_cycles_at_distance_1")
			if math.Abs(offset-float64(stall)) >= 0.25 {
				verdict = "contradicts"
				contradictions = append(contradictions, fmt.Sprintf("%s -> %s (table %d, silicon %v)", names[i-1], names[i], stall, offset))
			}
			interlock["table_stall_cycles"], interlock["silicon_vs_table"] = stall, verdict
			pair["measured_interlock"] = interlock
			copy := clone(interlock)
			copy["from"], copy["to"] = pair["from"], pair["to"]
			measured = append(measured, copy)
		}
		pairs = append(pairs, pair)
	}
	unmodelled := clone(obj(obj(s.meta["analysis"])["unmodelled"]))
	unmodelled["items"] = missing
	out := object{"sequence": names, "stall_cycles_total": total, "issue_cycles_estimate": len(names) + total, "records": records,
		"pairs": pairs, "rule": s.meta["pipeline_rule"], "unmodelled": unmodelled}
	if len(measured) > 0 {
		out["measured_pairs"] = measured
		note := "The table and measured silicon stalls are reported side by side."
		if len(contradictions) > 0 {
			note += fmt.Sprintf(" This sequence has %d pair(s) where silicon contradicts the table: %s.", len(contradictions), strings.Join(contradictions, ", "))
		}
		out["measured_interlocks_note"] = note
	}
	return out
}

func (s *service) measurement(tool string, a object) object {
	base := clone(obj(s.meta[map[string]string{"measured_timing": "timing", "example_measured_semantics": "semantics",
		"manual_errata": "errata", "measured_costs": "costs", "pie_cost_estimate": "cost_estimate"}[tool]]))
	q := query(a, "instruction")
	switch tool {
	case "measured_timing":
		if q != "" {
			base["measurements"] = filter(rows(base, "measurements"), func(r object) bool { return containsUpper(str(r, "case"), q) })
			base["derived"] = filter(rows(base, "derived"), func(r object) bool { return containsUpper(str(r, "instruction"), q) })
			out := filter(rows(base, "interlocks"), func(r object) bool { return matchInstructions(r, q, "producer", "consumer") })
			base["interlocks"] = out
			if len(out) == 0 {
				delete(base, "how_to_read")
			}
		}
	case "example_measured_semantics":
		if q != "" {
			base["findings"] = filter(rows(base, "findings"), func(r object) bool {
				return containsUpper(strings.Join(stringsOf(r, "instructions"), " "), q) || containsUpper(str(r, "claim"), q)
			})
			base["printed_not_interpreted"] = filter(rows(base, "printed_not_interpreted"), func(r object) bool { return containsUpper(str(r, "instruction"), q) })
		}
	case "manual_errata":
		if q != "" {
			base["instructions"] = filter(rows(base, "instructions"), func(r object) bool { return containsUpper(str(r, "instruction"), q) })
		}
	case "measured_costs":
		return s.filterCosts(base, a)
	case "pie_cost_estimate":
		return costEstimate(base, a)
	}
	return base
}

func filter(input []object, keep func(object) bool) []object {
	out := []object{}
	for _, r := range input {
		if keep(r) {
			out = append(out, r)
		}
	}
	return out
}

func (s *service) filterCosts(base, a object) object {
	section := strings.TrimSpace(str(a, "section"))
	q := query(a, "query")
	names, counts, out := []string{}, object{}, []object{}
	chosen := map[string]bool{}
	for _, item := range rows(base, "sections") {
		name := str(item, "name")
		names = append(names, name)
		if section != "" && name != section {
			continue
		}
		counts[name] = 0
		for _, row := range rows(s.costSource, name) {
			body, _ := json.Marshal(row)
			if containsUpper(string(body), q) {
				chosen[str(row, "id")] = true
			}
		}
	}
	if section != "" && len(counts) == 0 {
		return object{"found": false, "query": a["section"], "sections": names,
			"hint": "Ask for one of the sections above, or leave the argument empty for the index."}
	}
	for _, item := range rows(base, "items") {
		if chosen[str(item, "id")] {
			key := str(item, "section")
			counts[key] = num(counts, key, 0) + 1
			out = append(out, item)
		}
	}
	base["counts"], base["count"], base["items"] = counts, len(out), out
	return base
}

func costEstimate(base, a object) object {
	keys := []string{"blocks", "instructions_per_block", "stores_per_block", "stalls_per_block", "runs", "cycles_outside_loop_per_run", "divisions_in_row_setup"}
	requested, bad := object{}, object{}
	for _, k := range keys {
		requested[k] = num(a, k, 0)
		if k != "blocks" && k != "instructions_per_block" && num(a, k, 0) < 0 {
			bad[k] = a[k]
		}
	}
	blocks, instructions := num(a, "blocks", 0), num(a, "instructions_per_block", 0)
	if blocks < 1 || instructions < 1 {
		return object{"error": "nothing_to_estimate", "hint": "blocks and instructions_per_block are the number of loop bodies and the static instruction count of one body; both must be positive."}
	}
	if len(bad) > 0 {
		return object{"error": "negative_term", "terms": bad}
	}
	constants := obj(base["constants"])
	factor := func(key string) float64 { return decimal(obj(constants[key]), "value") }
	per := float64(instructions) + factor("store_extra")*float64(num(a, "stores_per_block", 0)) + float64(num(a, "stalls_per_block", 0))
	core := float64(blocks) * per
	runs := num(a, "runs", 0)
	scaffold := float64(runs) * float64(num(a, "cycles_outside_loop_per_run", 0))
	setup := float64(num(a, "divisions_in_row_setup", 0)) * factor("division_cycles")
	total := core + scaffold + setup
	base["requested"] = requested
	base["terms"] = object{"vector_core_cycles": core, "per_block": per, "scaffold_cycles": scaffold, "row_setup_cycles": setup,
		"total_before_the_real_operation_factor": total}
	base["real_operation_band_cycles"] = []float64{math.RoundToEven(total*factor("factor_low")*10) / 10, math.RoundToEven(total*factor("factor_high")*10) / 10}
	if runs == 0 {
		delete(base, "warnings")
	}
	return base
}

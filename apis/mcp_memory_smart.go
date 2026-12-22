package apis

import (
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"dbx"
	"github.com/bosbase/bosbase-enterprise/core"
)

// Smarter memories: typed memories with a priority, hybrid (RRF) search ranking,
// LLM judged conflict resolution when memories are saved and an automatically
// maintained persona of the user.
//
// The design follows the layered memory of agent memory systems:
//
//	L1  atomic memories      (kind persona / episodic / instruction + priority)
//	L1  conflict resolution  (store / update / merge / skip against similar memories)
//	L3  persona              (a profile document of the user, rewritten only when
//	                          the new memories contradict or extend it)

const (
	mcpPersonaTag         = "persona-profile"
	mcpPersonaTitle       = "User persona"
	mcpPersonaMaxChars    = 4000
	mcpPersonaSourceLimit = 60
	mcpPersonaEveryDef    = 5
	mcpResolveCandidates  = 5
	mcpRRFK               = 60
	mcpPriorityDrop       = 50
	mcpInstructionMinPrio = 90

	// mcpClientEmbeddingLabel names the embeddings computed by the calling AI
	mcpClientEmbeddingLabel = "client"
)

// mcpMemoryKinds are the types of a memory (metadata.kind).
var mcpMemoryKinds = map[string]string{
	"persona":     "stable attributes, preferences, skills and habits of the user",
	"episodic":    "something that happened: an event, a decision, a plan or an outcome",
	"instruction": "a long-term rule for the AI: behaviour, format or tone",
	"fact":        "any other durable fact (project, environment, convention)",
}

func mcpNormalizeKind(kind string) (string, error) {
	kind = strings.ToLower(strings.TrimSpace(kind))
	if kind == "" {
		return "", nil
	}
	if _, ok := mcpMemoryKinds[kind]; !ok {
		return "", mcpToolErr("kind must be one of persona, episodic, instruction, fact.")
	}
	return kind, nil
}

// mcpApplyFactMeta adds the kind, priority and event time to the metadata of a memory.
func mcpApplyFactMeta(metadata map[string]any, kind string, priority *int, eventTime string) (map[string]any, error) {
	kind, err := mcpNormalizeKind(kind)
	if err != nil {
		return nil, err
	}
	out := map[string]any{}
	for k, v := range metadata {
		out[k] = v
	}
	if kind != "" {
		out["kind"] = kind
	}
	if priority != nil {
		p := *priority
		if p < -1 {
			p = -1
		}
		if p > 100 {
			p = 100
		}
		out["priority"] = p
	}
	if t := strings.TrimSpace(eventTime); t != "" {
		out["eventTime"] = t
	}
	return out, nil
}

func (r *mcpMemoryRow) kind() string {
	k, _ := r.metadata()["kind"].(string)
	return k
}

// priority returns the priority of the memory (0 when it has none).
func (r *mcpMemoryRow) priority() int {
	switch v := r.metadata()["priority"].(type) {
	case float64:
		return int(v)
	case string:
		n, _ := strconv.Atoi(v)
		return n
	}
	return 0
}

// mcpRankBoost raises the rank of the important memories a little.
func mcpRankBoost(r *mcpMemoryRow) float64 {
	boost := 1.0
	switch p := r.priority(); {
	case p == -1:
		boost += 0.2
	case p > 0:
		boost += 0.2 * float64(p) / 100
	}
	if r.Pinned {
		boost += 0.05
	}
	return boost
}

// mcpFuseRankings merges the semantic and the keyword ranking with the reciprocal rank
// fusion (a memory found by both searches ranks first), then favours the important
// memories. The score of the result is scaled to 0..1 (1 = first of both rankings).
func mcpFuseRankings(semantic, keyword []*mcpMemoryRow, limit int) []*mcpMemoryRow {
	if len(semantic) == 0 {
		// keyword search only: keep its own scores
		out := append([]*mcpMemoryRow{}, keyword...)
		for _, r := range out {
			r.Score *= mcpRankBoost(r)
		}
		sort.SliceStable(out, func(i, j int) bool { return out[i].Score > out[j].Score })
		if len(out) > limit {
			out = out[:limit]
		}
		return out
	}

	// the closest memories of a vector search are always returned, however far they are:
	// keep only those about as close as the best one so that unrelated memories don't enter the fusion
	if semantic[0].Score > 0 {
		kept := semantic[:0:0]
		for _, r := range semantic {
			if r.Score >= 0.5*semantic[0].Score {
				kept = append(kept, r)
			}
		}
		semantic = kept
	}

	type entry struct {
		row   *mcpMemoryRow
		score float64
	}
	entries := map[string]*entry{}
	order := []string{}
	add := func(rows []*mcpMemoryRow) {
		for rank, r := range rows {
			en, ok := entries[r.Id]
			if !ok {
				en = &entry{row: r}
				entries[r.Id] = en
				order = append(order, r.Id)
			}
			en.score += 1.0 / float64(mcpRRFK+rank+1)
		}
	}
	add(semantic)
	add(keyword)

	max := 2.0 / float64(mcpRRFK+1)
	out := make([]*mcpMemoryRow, 0, len(order))
	for _, id := range order {
		en := entries[id]
		en.row.Score = en.score / max * mcpRankBoost(en.row)
		out = append(out, en.row)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Score > out[j].Score })
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}

// -------------------------------------------------------------------
// Conflict resolution
// -------------------------------------------------------------------

const mcpResolveSystemPrompt = `You maintain the long-term memory of an AI assistant. For every NEW memory you get the EXISTING memories that look similar. Decide what to do with each new memory.

Actions:
- "store": the new memory is a different fact. Keep both. Use it when no candidate describes the same thing.
- "skip": a candidate already says the same or says it better. The new memory adds nothing.
- "update": the new memory is about the same fact or event and is more specific, more recent or corrects the candidate. The new memory replaces the candidate (keep the details of the candidate which are still correct).
- "merge": several memories describe the same fact or its evolution, they don't contradict each other and complete each other. Write one complete memory.

Rules:
- Work for every new memory independently. When its candidate list is empty the action is "store".
- target_ids lists the ids of the candidates which are replaced (one or more). They must come from the candidate list of that new memory. Empty for "store" and "skip".
- "update" and "merge" need merged_content: the final text of the memory, self-contained (names instead of pronouns), in the language of the candidates, without redundancy.
- A candidate with a more recent "updated" time than the event time of the new memory must not be overwritten with "update": use "merge" for complementary information or "skip".
- When two memories contradict each other, the more recent one wins.
- A candidate can be the target of one decision only. When several new memories concern the same candidate, put the information of all of them into the merged_content of the first one and give "skip" (with that candidate as target) to the others.
- merged_kind (persona|episodic|instruction|fact) and merged_priority (0-100, -1 for a strict global rule) are the best values for the final memory. A merged memory is more complete, so its priority can be a little higher.

Return ONLY a JSON object: {"decisions":[{"index":0,"action":"store|skip|update|merge","target_ids":["id"],"merged_content":"...","merged_kind":"fact","merged_priority":70}]}
One decision per new memory, in the order of the input.`

type mcpResolveDecision struct {
	Index          int      `json:"index"`
	Action         string   `json:"action"`
	TargetIds      []string `json:"target_ids"`
	MergedContent  string   `json:"merged_content"`
	MergedKind     string   `json:"merged_kind"`
	MergedPriority *int     `json:"merged_priority"`
	// MergedDescription is the index line of the merged memory.
	MergedDescription string `json:"merged_description"`
	// MergedEmbedding is the embedding of the merged content computed by the calling AI.
	MergedEmbedding []float64 `json:"merged_embedding"`
	EmbeddingModel  string    `json:"embedding_model"`
}

// mcpPendingFact is a fact to save with the existing memories similar to it.
type mcpPendingFact struct {
	fact       mcpFactInput
	candidates []*mcpMemoryRow
}

// mcpResolveCandidatesFor finds the existing private memories similar to a fact. A fact
// which carries its own embedding is searched with it (no embedding provider needed).
func mcpResolveCandidatesFor(e *core.RequestEvent, scope *mcpScope, namespace string, f mcpFactInput) []*mcpMemoryRow {
	query := map[string]any{
		"query": strings.TrimSpace(f.Title + "\n" + f.Content), "namespace": namespace, "limit": mcpResolveCandidates + 3,
		"includeShared": false, "noTouch": true,
	}
	if len(f.Embedding) > 0 {
		query["embedding"] = f.Embedding
		query["embeddingModel"] = f.EmbeddingModel
	}
	raw, _ := json.Marshal(query)
	out, err := mcpMemorySearch(e, raw)
	if err != nil {
		return nil
	}
	res, _ := out.(map[string]any)
	items, _ := res["results"].([]map[string]any)
	ids := []string{}
	for _, item := range items {
		if id, _ := item["id"].(string); id != "" {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	rows, err := mcpLoadMemories(e.App, ids, []string{scope.writeOwner})
	if err != nil {
		return nil
	}
	byId := map[string]*mcpMemoryRow{}
	for _, r := range rows {
		byId[r.Id] = r
	}
	candidates := []*mcpMemoryRow{}
	for _, id := range ids {
		if r := byId[id]; r != nil && mcpIsPlainMemory(scope, r) {
			candidates = append(candidates, r)
			if len(candidates) >= mcpResolveCandidates {
				break
			}
		}
	}
	return candidates
}

// mcpIsPlainMemory tells the memories a conflict resolution may rewrite: not a note, a
// session summary, a project summary or the persona.
func mcpIsPlainMemory(scope *mcpScope, r *mcpMemoryRow) bool {
	if r.Path != "" || !scope.canModify(r, false) {
		return false
	}
	for _, t := range r.tags() {
		if t == mcpSessionTag || t == mcpProjectSummaryTag || t == mcpPersonaTag {
			return false
		}
	}
	return true
}

func mcpGatherCandidates(e *core.RequestEvent, scope *mcpScope, namespace string, facts []mcpFactInput) []mcpPendingFact {
	items := make([]mcpPendingFact, len(facts))
	for i, f := range facts {
		items[i].fact = f
		items[i].candidates = mcpResolveCandidatesFor(e, scope, namespace, f)
	}
	return items
}

// mcpResolveFacts saves the facts after an LLM compared them with the similar existing
// memories: a fact is stored, skipped, replaces a memory or is merged with several ones.
func mcpResolveFacts(e *core.RequestEvent, scope *mcpScope, namespace string, facts []mcpFactInput, channel, model string) ([]map[string]any, error) {
	items := mcpGatherCandidates(e, scope, namespace, facts)
	valid := map[string]*mcpMemoryRow{}
	anyCandidate := false
	for _, it := range items {
		for _, c := range it.candidates {
			valid[c.Id] = c
			anyCandidate = true
		}
	}

	decisions := map[int]mcpResolveDecision{}
	if anyCandidate {
		var b strings.Builder
		b.WriteString("Current time: " + time.Now().UTC().Format(time.RFC3339) + "\n\n")
		for i, it := range items {
			if len(it.candidates) == 0 {
				continue
			}
			b.WriteString(fmt.Sprintf("NEW MEMORY %d: %s\n", i, strings.Join(strings.Fields(it.fact.Content), " ")))
			if t, _ := it.fact.Metadata["eventTime"].(string); t != "" {
				b.WriteString("  event time: " + t + "\n")
			}
			b.WriteString("  candidates:\n")
			for _, c := range it.candidates {
				b.WriteString(fmt.Sprintf("  - id=%s kind=%s priority=%d updated=%s content=%s\n",
					c.Id, c.kind(), c.priority(), c.Updated, mcpTruncate(strings.Join(strings.Fields(c.Content), " "), 400)))
			}
			b.WriteString("\n")
		}
		out := struct {
			Decisions []mcpResolveDecision `json:"decisions"`
		}{}
		var llmErr error
		for attempt := 0; attempt < 2; attempt++ {
			// room for the thinking of reasoning models
			if _, llmErr = mcpLLMJSON(e, channel, model, mcpResolveSystemPrompt+mcpLanguageHint(b.String()), b.String(), 8192, &out); llmErr == nil {
				break
			}
		}
		if llmErr != nil {
			return nil, llmErr
		}
		for _, d := range out.Decisions {
			decisions[d.Index] = d
		}
	}
	return mcpApplyDecisions(e, scope, namespace, items, decisions, valid)
}

// mcpApplyDecisions saves the facts as decided (by the server LLM or by the calling AI).
// valid holds the memories a decision may target.
func mcpApplyDecisions(e *core.RequestEvent, scope *mcpScope, namespace string, items []mcpPendingFact, decisions map[int]mcpResolveDecision, valid map[string]*mcpMemoryRow) ([]map[string]any, error) {
	results := make([]map[string]any, 0, len(items))
	gone := map[string]bool{} // memories deleted by an earlier merge
	for i, it := range items {
		d, ok := decisions[i]
		action := strings.ToLower(strings.TrimSpace(d.Action))
		if !ok || action == "" {
			action = "store"
		}

		targets := []*mcpMemoryRow{}
		seen := map[string]bool{}
		for _, id := range d.TargetIds {
			if c := valid[id]; c != nil && !gone[id] && !seen[id] {
				seen[id] = true
				targets = append(targets, c)
			}
		}
		if len(targets) == 0 && action != "store" {
			if action == "skip" {
				results = append(results, map[string]any{"action": "unchanged", "reason": "skipped"})
				continue
			}
			action = "store"
		}

		switch action {
		case "skip":
			mcpTouchMemories(e.App, scope.writeOwner, []string{targets[0].Id})
			results = append(results, map[string]any{"id": targets[0].Id, "title": targets[0].Title, "action": "unchanged", "reason": "already known"})
		case "update", "merge":
			// an earlier decision may have rewritten the first target: work on its current state
			if fresh, err := mcpLoadMemories(e.App, []string{targets[0].Id}, []string{scope.writeOwner}); err == nil && len(fresh) == 1 {
				targets[0] = fresh[0]
			}
			r, err := mcpApplyMerge(e, scope, it.fact, targets, d)
			if err != nil {
				return nil, err
			}
			if removed, ok := r["mergedFrom"].([]string); ok {
				for _, id := range removed {
					gone[id] = true
				}
			}
			r["action"] = map[string]string{"update": "updated", "merge": "merged"}[action]
			results = append(results, r)
		default:
			r, err := mcpRememberFact(e, scope, namespace, it.fact, 0)
			if err != nil {
				return nil, err
			}
			results = append(results, r)
		}
	}
	return results, nil
}

// mcpApplyMerge writes the merged memory into the first target and removes the others.
func mcpApplyMerge(e *core.RequestEvent, scope *mcpScope, fact mcpFactInput, targets []*mcpMemoryRow, d mcpResolveDecision) (map[string]any, error) {
	primary := targets[0]
	content := strings.TrimSpace(d.MergedContent)
	if content == "" {
		content = strings.TrimSpace(fact.Content)
	}

	tags := append([]string{}, fact.Tags...)
	pinned := fact.Pinned != nil && *fact.Pinned
	for _, t := range targets {
		tags = append(tags, t.tags()...)
		pinned = pinned || t.Pinned
	}
	tags = normalizeTags(tags)

	metadata := primary.metadata()
	kind := d.MergedKind
	if kind == "" {
		kind, _ = fact.Metadata["kind"].(string)
	}
	var priority *int
	if d.MergedPriority != nil {
		priority = d.MergedPriority
	} else if p, ok := fact.Metadata["priority"].(float64); ok {
		pi := int(p)
		priority = &pi
	}
	eventTime, _ := fact.Metadata["eventTime"].(string)
	if kind == "" {
		kind = primary.kind()
	}
	if _, err := mcpNormalizeKind(kind); err != nil {
		kind = ""
	}
	metadata, err := mcpApplyFactMeta(metadata, kind, priority, eventTime)
	if err != nil {
		return nil, err
	}
	if description := d.MergedDescription; description != "" {
		metadata = mcpSetDescription(metadata, description)
	} else if fact.Description != "" {
		metadata = mcpSetDescription(metadata, fact.Description)
	}
	metadata["mergedAt"] = time.Now().UTC().Format(time.RFC3339)

	in := &mcpSaveInput{Content: &content, Tags: &tags, Metadata: &metadata, Pinned: &pinned}
	vector, label := d.MergedEmbedding, d.EmbeddingModel
	if len(vector) == 0 && strings.TrimSpace(d.MergedContent) == "" {
		// the new text replaces the old one as it is: its embedding is the one of the fact
		vector, label = fact.Embedding, fact.EmbeddingModel
	}
	if len(vector) > 0 {
		if label == "" {
			label = mcpClientEmbeddingLabel
		}
		in.Embedding, in.EmbeddingModel = vector, label
	}
	if t := strings.TrimSpace(fact.Title); t != "" {
		in.Title = &t
	}
	saved, warning, err := mcpSaveMemory(e, scope, primary, in, nil)
	if err != nil {
		return nil, err
	}

	removed := []string{}
	if len(targets) > 1 {
		ids := make([]any, 0, len(targets)-1)
		for _, t := range targets[1:] {
			ids = append(ids, t.Id)
			removed = append(removed, t.Id)
		}
		if _, err := e.App.DB().Delete(mcpMemoriesTable, dbx.And(dbx.In("id", ids...), dbx.HashExp{"owner": scope.writeOwner})).Execute(); err != nil {
			return nil, err
		}
	}

	result := map[string]any{"id": saved.Id, "title": saved.Title, "previous": mcpTruncate(primary.Content, 300)}
	if len(removed) > 0 {
		result["mergedFrom"] = removed
	}
	if warning != "" {
		result["warning"] = warning
	}
	return result, nil
}

// -------------------------------------------------------------------
// Persona
// -------------------------------------------------------------------

const mcpPersonaSystemPrompt = `You maintain the persona of a user: a profile document which an AI assistant reads before every conversation to know who the user is.

You get the CURRENT PERSONA (may be empty) and the NEW OR CHANGED MEMORIES about the user since it was written.

First classify the memories against the current persona, with this priority (the first match wins):
1. "conflict": a memory invalidates, contradicts or replaces something the persona still asserts.
2. "boundary_change": a memory durably restricts or widens where a rule of the persona applies.
3. "new_rule": a memory adds a separate durable fact, preference or rule which the persona doesn't contain.
4. "reinforcement": the memories only repeat or support what the persona already says.
5. "none": the memories add nothing durable about the user (events of one day, project details...).
A historical statement is context, not a belief: when the persona already holds the replacement, a memory that tells the change is "reinforcement".

Then:
- For "conflict", "boundary_change" and "new_rule" (or when the persona is empty and there is something durable to say) write the complete new persona in "persona". Keep what is still true, apply the changes and drop what is obsolete.
- For "reinforcement" and "none" return an empty "persona": the current one stays.

Persona format: Markdown, at most 2500 characters, in the language of the memories, written about "the user" in the third person. Use these sections when there is something to say: Identity (name, role, location, languages), Preferences (tools, style, food...), Skills and work, Standing instructions for the AI (rules the user gave; strict rules first), Current focus. Short bullet points, no speculation, no secrets (passwords, keys, tokens).

Return ONLY a JSON object: {"change":"conflict|boundary_change|new_rule|reinforcement|none","reason":"one sentence","persona":"markdown or empty"}`

var mcpPriorityRegexp = `^-?[0-9]+$`

// mcpPersonaSourceWhere selects the memories that can change the persona: the
// persona and instruction memories and the important ones.
func mcpPersonaSourceWhere(params dbx.Params) string {
	for k, tag := range map[string]string{"pSession": mcpSessionTag, "pSummary": mcpProjectSummaryTag, "pPersona": mcpPersonaTag} {
		raw, _ := json.Marshal([]string{tag})
		params[k] = string(raw)
	}
	params["pPrio"] = mcpPriorityRegexp
	return `[[path]] = '' AND NOT [[tags]] @> {:pSession}::jsonb AND NOT [[tags]] @> {:pSummary}::jsonb AND NOT [[tags]] @> {:pPersona}::jsonb
		AND ([[metadata]]->>'kind' IN ('persona', 'instruction')
			OR ([[metadata]]->>'priority' ~ {:pPrio} AND ([[metadata]]->>'priority')::int >= 80))`
}

func mcpLoadPersona(app core.App, owner string) *mcpMemoryRow {
	raw, _ := json.Marshal([]string{mcpPersonaTag})
	rows, err := mcpLoadContextRows(app, owner, "[[tags]] @> {:personaTag}::jsonb", dbx.Params{"personaTag": string(raw)}, "[[updated]] DESC", 1)
	if err != nil || len(rows) == 0 {
		return nil
	}
	return rows[0]
}

// mcpPersonaChanged loads the memories that changed since the persona was last checked.
func mcpPersonaChanged(app core.App, owner string, since time.Time, limit int) ([]*mcpMemoryRow, error) {
	params := dbx.Params{}
	where := mcpPersonaSourceWhere(params)
	if !since.IsZero() {
		params["pSince"] = since.UTC().Format(time.RFC3339Nano)
		where += " AND [[updated]] > {:pSince}::timestamptz"
	}
	return mcpLoadContextRows(app, owner, where, params,
		`CASE WHEN [[metadata]]->>'priority' ~ '^-?[0-9]+$' THEN ([[metadata]]->>'priority')::int ELSE 0 END DESC, [[updated]] DESC`, limit)
}

func mcpPersonaCheckedAt(p *mcpMemoryRow) time.Time {
	if p == nil {
		return time.Time{}
	}
	s, _ := p.metadata()["checkedAt"].(string)
	t, _ := time.Parse(time.RFC3339Nano, s)
	return t
}

// mcpPersonaRefresh updates the persona when the memories changed in a way that matters.
func mcpPersonaRefresh(e *core.RequestEvent, scope *mcpScope, channel, model string, force bool) (map[string]any, error) {
	if scope.writeOwner == "" {
		return nil, mcpToolErr("The persona is private to a user.")
	}
	current := mcpLoadPersona(e.App, scope.writeOwner)
	since := mcpPersonaCheckedAt(current)
	if force {
		since = time.Time{}
	}
	changed, err := mcpPersonaChanged(e.App, scope.writeOwner, since, mcpPersonaSourceLimit)
	if err != nil {
		return nil, err
	}
	if len(changed) == 0 {
		return map[string]any{"action": "unchanged", "reason": "no new or changed memories since the last check", "changed": 0}, nil
	}

	var b strings.Builder
	b.WriteString("CURRENT PERSONA:\n")
	if current != nil {
		b.WriteString(current.Content)
	} else {
		b.WriteString("(empty)")
	}
	b.WriteString("\n\nNEW OR CHANGED MEMORIES:\n")
	for _, r := range changed {
		kind := r.kind()
		if kind == "" {
			kind = "fact"
		}
		b.WriteString(fmt.Sprintf("- [%s, priority %d, %s] %s\n", kind, r.priority(), mcpShortTime(r.Updated),
			mcpTruncate(strings.Join(strings.Fields(r.Content), " "), 500)))
	}

	out := struct {
		Change  string `json:"change"`
		Reason  string `json:"reason"`
		Persona string `json:"persona"`
	}{}
	res, err := mcpLLMJSON(e, channel, model, mcpPersonaSystemPrompt+mcpLanguageHint(b.String()), b.String(), 6144, &out)
	if err != nil {
		return nil, err
	}
	change := strings.ToLower(strings.TrimSpace(out.Change))
	persona := strings.TrimSpace(out.Persona)
	if len(persona) > mcpPersonaMaxChars {
		persona = persona[:mcpPersonaMaxChars]
	}
	rewrite := persona != "" && change != "reinforcement" && change != "none"

	if !rewrite {
		persona = ""
	}
	result, err := mcpPersonaSave(e, scope, current, persona, change, out.Reason, len(changed))
	if err != nil {
		return nil, err
	}
	result["model"] = res["model"]
	return result, nil
}

func mcpPersonaEvery() int {
	if v := strings.TrimSpace(os.Getenv("MCP_MEMORY_PERSONA_EVERY")); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return mcpPersonaEveryDef
}

// mcpMaybeRefreshPersona refreshes the persona once enough memories changed. It never
// fails the caller: the outcome is returned as a result or an error message.
func mcpMaybeRefreshPersona(e *core.RequestEvent, scope *mcpScope, channel, model string) map[string]any {
	every := mcpPersonaEvery()
	if every <= 0 || scope.writeOwner == "" {
		return nil
	}
	current := mcpLoadPersona(e.App, scope.writeOwner)
	changed, err := mcpPersonaChanged(e.App, scope.writeOwner, mcpPersonaCheckedAt(current), every)
	if err != nil || len(changed) < every {
		return nil
	}
	res, err := mcpPersonaRefresh(e, scope, channel, model, false)
	if err != nil {
		return map[string]any{"error": err.Error()}
	}
	return res
}

func mcpMemoryPersona(e *core.RequestEvent, args json.RawMessage) (any, error) {
	scope, err := mcpResolveScope(e, args)
	if err != nil {
		return nil, err
	}
	if scope.writeOwner == "" {
		return nil, mcpToolErr("The persona is private to a user.")
	}
	payload := struct {
		Action  string `json:"action"`
		Force   bool   `json:"force"`
		Channel string `json:"channel"`
		Model   string `json:"model"`
		Persona string `json:"persona"`
		Change  string `json:"change"`
		Reason  string `json:"reason"`
	}{}
	if err := mcpBindArgs(args, &payload); err != nil {
		return nil, err
	}

	switch strings.ToLower(strings.TrimSpace(payload.Action)) {
	case "", "get":
		current := mcpLoadPersona(e.App, scope.writeOwner)
		changed, _ := mcpPersonaChanged(e.App, scope.writeOwner, mcpPersonaCheckedAt(current), 100)
		result := map[string]any{"exists": current != nil, "pending": len(changed)}
		if current != nil {
			result["persona"] = current.Content
			result["updated"] = current.Updated
			result["lastChange"] = current.metadata()["lastChange"]
			result["checkedAt"] = current.metadata()["checkedAt"]
		}
		return result, nil
	case "refresh":
		res, err := mcpPersonaRefresh(e, scope, payload.Channel, payload.Model, payload.Force)
		if err != nil && strings.Contains(err.Error(), "No LLM channel") {
			return nil, mcpToolErr("The server has no LLM channel: use action review (you get the changed memories) and then action set with the persona you wrote.")
		}
		return res, err
	case "review":
		return mcpPersonaReview(e, scope, payload.Force)
	case "set":
		return mcpPersonaSet(e, scope, payload.Persona, payload.Change, payload.Reason)
	case "clear":
		current := mcpLoadPersona(e.App, scope.writeOwner)
		if current == nil {
			return map[string]any{"deleted": false}, nil
		}
		if _, err := e.App.DB().Delete(mcpMemoriesTable, dbx.HashExp{"id": current.Id, "owner": scope.writeOwner}).Execute(); err != nil {
			return nil, err
		}
		return map[string]any{"deleted": true}, nil
	}
	return nil, mcpToolErr("action must be get, review, set, refresh or clear.")
}

// mcpClientModelLabel is the model name stored with an embedding computed by the calling AI.
func mcpClientModelLabel(vector []float64, label string) string {
	if len(vector) == 0 {
		return ""
	}
	if label = strings.TrimSpace(label); label != "" {
		return label
	}
	return mcpClientEmbeddingLabel
}

// -------------------------------------------------------------------
// Resolution by the calling AI (no LLM channel or embedding provider on the server)
// -------------------------------------------------------------------

type mcpResolveDecisionArg struct {
	Index             int       `json:"index"`
	Action            string    `json:"action"`
	TargetIds         []string  `json:"targetIds"`
	MergedContent     string    `json:"mergedContent"`
	MergedKind        string    `json:"mergedKind"`
	MergedPriority    *int      `json:"mergedPriority"`
	MergedDescription string    `json:"mergedDescription"`
	MergedEmbedding   []float64 `json:"mergedEmbedding"`
	EmbeddingModel    string    `json:"embeddingModel"`
}

// mcpMemoryResolve saves facts without duplicates, the AI decides: without decisions it
// returns the similar existing memories of every fact, with decisions it applies them.
func mcpMemoryResolve(e *core.RequestEvent, args json.RawMessage) (any, error) {
	scope, err := mcpResolveScope(e, args)
	if err != nil {
		return nil, err
	}
	if scope.writeOwner == "" {
		return nil, mcpToolErr("Memories are always private and can't be shared.")
	}
	payload := struct {
		Namespace string                  `json:"namespace"`
		Facts     []mcpFactInput          `json:"facts"`
		Decisions []mcpResolveDecisionArg `json:"decisions"`
		Tags      []string                `json:"tags"`
	}{}
	if err := mcpBindArgs(args, &payload); err != nil {
		return nil, err
	}
	namespace := strings.TrimSpace(payload.Namespace)
	if namespace == "" {
		namespace = mcpDefaultNamespace
	}
	facts := []mcpFactInput{}
	for _, f := range payload.Facts {
		if strings.TrimSpace(f.Content) != "" {
			f.Tags = append(append([]string{}, f.Tags...), payload.Tags...)
			facts = append(facts, f)
		}
	}
	if len(facts) == 0 {
		return nil, mcpToolErr("facts is required: the memories to save, each with content (and kind, priority, embedding).")
	}
	if len(facts) > 50 {
		return nil, mcpToolErr("Too many facts (max 50).")
	}

	if len(payload.Decisions) == 0 {
		items := mcpGatherCandidates(e, scope, namespace, facts)
		out := make([]map[string]any, len(items))
		for i, it := range items {
			candidates := make([]map[string]any, len(it.candidates))
			for j, c := range it.candidates {
				candidates[j] = map[string]any{
					"id": c.Id, "title": c.Title, "content": mcpTruncate(c.Content, 600), "kind": c.kind(),
					"priority": c.priority(), "updated": c.Updated, "pinned": c.Pinned,
				}
			}
			out[i] = map[string]any{"index": i, "content": it.fact.Content, "candidates": candidates}
		}
		return map[string]any{
			"project": namespace,
			"facts":   out,
			"next": "Nothing was saved. For each fact decide: store (different fact), skip (a candidate already says it), update (the fact replaces a candidate, " +
				"more specific or more recent) or merge (several memories complete each other: write one memory). The more recent information wins. " +
				"Then call memory_resolve again with the same facts and decisions: [{index, action, targetIds, mergedContent (update/merge), mergedKind, mergedPriority, mergedEmbedding}]. " +
				"A fact without a decision is stored.",
		}, nil
	}

	// the decisions may target the plain memories of the user only
	ids := []string{}
	for _, d := range payload.Decisions {
		ids = append(ids, d.TargetIds...)
	}
	valid := map[string]*mcpMemoryRow{}
	if len(ids) > 0 {
		rows, err := mcpLoadMemories(e.App, ids, []string{scope.writeOwner})
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			if mcpIsPlainMemory(scope, r) {
				valid[r.Id] = r
			}
		}
	}
	decisions := map[int]mcpResolveDecision{}
	for _, d := range payload.Decisions {
		if d.Index < 0 || d.Index >= len(facts) {
			return nil, mcpToolErr(fmt.Sprintf("decision index %d is out of range (0-%d).", d.Index, len(facts)-1))
		}
		action := strings.ToLower(strings.TrimSpace(d.Action))
		if action != "store" && action != "skip" && action != "update" && action != "merge" {
			return nil, mcpToolErr("action must be store, skip, update or merge.")
		}
		if (action == "update" || action == "merge") && len(d.TargetIds) == 0 {
			return nil, mcpToolErr(fmt.Sprintf("decision %d: %s needs targetIds.", d.Index, action))
		}
		for _, id := range d.TargetIds {
			if valid[id] == nil {
				return nil, mcpToolErr(fmt.Sprintf("decision %d: memory %s is not one of your plain memories.", d.Index, id))
			}
		}
		decisions[d.Index] = mcpResolveDecision{
			Index: d.Index, Action: action, TargetIds: d.TargetIds, MergedContent: d.MergedContent, MergedKind: d.MergedKind,
			MergedPriority: d.MergedPriority, MergedEmbedding: d.MergedEmbedding, EmbeddingModel: d.EmbeddingModel,
			MergedDescription: d.MergedDescription,
		}
	}
	items := make([]mcpPendingFact, len(facts))
	for i, f := range facts {
		items[i].fact = f
	}
	results, err := mcpApplyDecisions(e, scope, namespace, items, decisions, valid)
	if err != nil {
		return nil, err
	}
	counts := map[string]int{}
	for _, r := range results {
		if a, _ := r["action"].(string); a != "" {
			counts[a]++
		}
	}
	out := map[string]any{"project": namespace, "facts": results, "created": counts["created"], "updated": counts["updated"], "merged": counts["merged"], "unchanged": counts["unchanged"]}
	if n := mcpPersonaPending(e.App, scope.writeOwner); every(n) {
		out["personaPending"] = n
		out["next"] = "Several persona or important memories changed: call memory_persona with action review, then set."
	}
	return out, nil
}

func every(pending int) bool {
	n := mcpPersonaEvery()
	return n > 0 && pending >= n
}

// mcpPersonaPending counts the memories that changed since the persona was last checked.
func mcpPersonaPending(app core.App, owner string) int {
	changed, _ := mcpPersonaChanged(app, owner, mcpPersonaCheckedAt(mcpLoadPersona(app, owner)), 100)
	return len(changed)
}

const mcpPersonaGuidelines = `The persona is a profile of the user which every AI reads before a conversation. Classify the changed memories against the current persona (the first match wins):
1. conflict: a memory invalidates or replaces something the persona asserts. 2. boundary_change: a memory restricts or widens where one of its rules applies. 3. new_rule: a memory adds a durable fact, preference or rule the persona doesn't hold. 4. reinforcement: the memories repeat what the persona says. 5. none: nothing durable.
For 1-3 write the complete new persona (keep what is still true, apply the changes, drop what is obsolete) and call memory_persona {action: "set", persona, change, reason}. For 4-5 call it with no persona: it only marks the memories as reviewed.
Format: Markdown, at most 2500 characters, about "the user" in the third person, in the language of the memories. Sections when useful: Identity, Preferences, Skills and work, Standing instructions for the AI (strict rules first), Current focus. No speculation, no secrets.`

// mcpPersonaReview gives the calling AI what it needs to rewrite the persona itself.
func mcpPersonaReview(e *core.RequestEvent, scope *mcpScope, force bool) (map[string]any, error) {
	current := mcpLoadPersona(e.App, scope.writeOwner)
	since := mcpPersonaCheckedAt(current)
	if force {
		since = time.Time{}
	}
	changed, err := mcpPersonaChanged(e.App, scope.writeOwner, since, mcpPersonaSourceLimit)
	if err != nil {
		return nil, err
	}
	items := make([]map[string]any, len(changed))
	for i, r := range changed {
		items[i] = map[string]any{"id": r.Id, "kind": r.kind(), "priority": r.priority(), "updated": r.Updated, "content": mcpTruncate(r.Content, 600)}
	}
	result := map[string]any{"exists": current != nil, "changed": items, "guidelines": mcpPersonaGuidelines}
	if current != nil {
		result["persona"] = current.Content
	}
	if len(items) == 0 {
		result["next"] = "Nothing changed since the last review: keep the persona."
	}
	return result, nil
}

// mcpPersonaSet stores a persona written by the calling AI, or marks the memories as
// reviewed when persona is empty.
func mcpPersonaSet(e *core.RequestEvent, scope *mcpScope, persona, change, reason string) (map[string]any, error) {
	persona = strings.TrimSpace(persona)
	if len(persona) > mcpPersonaMaxChars {
		return nil, mcpToolErr(fmt.Sprintf("The persona is too long (max %d characters).", mcpPersonaMaxChars))
	}
	current := mcpLoadPersona(e.App, scope.writeOwner)
	changed, _ := mcpPersonaChanged(e.App, scope.writeOwner, mcpPersonaCheckedAt(current), mcpPersonaSourceLimit)
	return mcpPersonaSave(e, scope, current, persona, strings.ToLower(strings.TrimSpace(change)), reason, len(changed))
}

// mcpPersonaSave writes the persona (when not empty) and records the review.
func mcpPersonaSave(e *core.RequestEvent, scope *mcpScope, current *mcpMemoryRow, persona, change, reason string, sourceCount int) (map[string]any, error) {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	metadata := map[string]any{}
	if current != nil {
		metadata = current.metadata()
	}
	metadata["checkedAt"] = now
	metadata["lastChange"] = change
	metadata["lastReason"] = reason
	metadata["sourceCount"] = sourceCount

	title := mcpPersonaTitle
	tags := []string{mcpPersonaTag}
	result := map[string]any{"change": change, "reason": reason, "changed": sourceCount}
	switch {
	case persona != "":
		metadata["generatedAt"] = now
		in := &mcpSaveInput{Namespace: mcpDefaultNamespace, Title: &title, Content: &persona, Tags: &tags, Metadata: &metadata, SkipEmbed: true}
		if _, _, err := mcpSaveMemory(e, scope, current, in, nil); err != nil {
			return nil, err
		}
		result["action"] = map[bool]string{true: "updated", false: "created"}[current != nil]
		result["persona"] = persona
	case current != nil:
		in := &mcpSaveInput{Metadata: &metadata}
		if _, _, err := mcpSaveMemory(e, scope, current, in, nil); err != nil {
			return nil, err
		}
		result["action"] = "unchanged"
		result["persona"] = current.Content
	default:
		result["action"] = "unchanged"
		result["reason"] = "nothing durable to write about the user yet"
	}
	return result, nil
}

// mcpMemoryCapabilities tells whether the server can embed texts and call an LLM; when it
// can't, the calling AI provides the embeddings and takes the decisions itself.
func mcpMemoryCapabilities(e *core.RequestEvent) map[string]any {
	embedding := false
	if t, err := embeddingPrimary(e.App); err == nil && t != nil {
		embedding = true
	}
	llm := false
	if _, err := llmFindChannel(e, "", ""); err == nil {
		llm = true
	}
	result := map[string]any{"serverEmbedding": embedding, "serverLLM": llm}
	switch {
	case !embedding && !llm:
		result["note"] = "No embedding provider and no LLM channel: recall through the memory index (\"description\" on memory_store), use memory_resolve and memory_persona review/set. Pass \"embedding\" only if you have an embedding model."
	case !embedding:
		result["note"] = "No embedding provider: recall through the memory index; memory_search matches words unless you pass \"embedding\" of your own embedding model."
	case !llm:
		result["note"] = "No LLM channel: use memory_resolve and memory_persona review/set instead of memory_extract and refresh."
	}
	return result
}

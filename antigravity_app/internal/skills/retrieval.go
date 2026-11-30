// ============================================================================
// File: internal/skills/retrieval.go
// Purpose: Honest BM25/metadata skill retrieval and 5-stage execution truth
//          (Available -> Applicable -> Loaded -> Executed -> VerifiedOutcome).
//          Excludes candidate, stale, revoked, and archived skills.
//          Uses ZERO hardcoded keyword intent routing and NEVER claims embeddings.
// ============================================================================

package skills

import (
	"math"
	"sort"
	"strings"
	"unicode"
)

// SkillLifecycleStage distinguishes catalog availability from actual loading,
// execution, and verified outcome.
type SkillLifecycleStage string

const (
	StageAvailable       SkillLifecycleStage = "AVAILABLE"
	StageApplicable      SkillLifecycleStage = "APPLICABLE"
	StageLoaded          SkillLifecycleStage = "LOADED"
	StageExecuted        SkillLifecycleStage = "EXECUTED"
	StageVerifiedOutcome SkillLifecycleStage = "VERIFIED_OUTCOME"
)

// RetrievedSkill pairs a catalog skill with its honest BM25 metadata relevance score
// and current execution lifecycle stage (initially StageApplicable, never StageExecuted).
type RetrievedSkill struct {
	Skill        Skill               `json:"skill"`
	Score        float64             `json:"score"`
	Stage        SkillLifecycleStage `json:"stage"`
	HasConflict  bool                `json:"hasConflict,omitempty"`
	ConflictWith []string            `json:"conflictWith,omitempty"`
}

// SkillRetrievalResult reports bounded metadata-BM25 retrieval results.
type SkillRetrievalResult struct {
	Query             string           `json:"query"`
	Backend           string           `json:"backend"` // "metadata_bm25_honest_no_embeddings"
	TotalAvailable    int              `json:"totalAvailable"`
	ApplicableMatches []RetrievedSkill `json:"applicableMatches"`
}

// skillStopwords filters domain-agnostic linguistic function words so BM25 retrieval
// does not spuriously match irrelevant queries on "the", "for", "with", "in", "and", etc.
var skillStopwords = map[string]bool{
	"the": true, "and": true, "for": true, "with": true, "from": true, "that": true,
	"this": true, "these": true, "those": true, "into": true, "onto": true, "over": true,
	"under": true, "about": true, "after": true, "before": true, "when": true, "where": true,
	"what": true, "which": true, "while": true, "how": true, "why": true, "who": true,
	"are": true, "was": true, "were": true, "been": true, "being": true, "have": true,
	"has": true, "had": true, "does": true, "did": true, "doing": true, "done": true,
	"can": true, "could": true, "should": true, "would": true, "will": true, "shall": true,
	"may": true, "might": true, "must": true, "not": true, "but": true, "all": true,
	"any": true, "each": true, "every": true, "some": true, "many": true, "much": true,
	"more": true, "most": true, "only": true, "also": true, "very": true, "just": true,
	"than": true, "then": true, "there": true, "here": true, "their": true, "them": true,
	"they": true, "our": true, "your": true, "you": true, "its": true, "use": true,
	"using": true, "used": true, "make": true, "get": true, "set": true, "run": true,
	"in": true, "on": true, "at": true, "by": true, "to": true, "of": true, "as": true,
	"is": true, "it": true, "be": true, "or": true, "an": true, "if": true, "do": true,
	"no": true, "so": true, "up": true, "out": true, "per": true, "via": true, "new": true,
	"của": true, "và": true, "các": true, "cho": true, "với": true, "trong": true,
	"là": true, "một": true, "những": true, "được": true, "từ": true, "khi": true,
	"này": true, "đó": true, "theo": true, "về": true, "hay": true, "hoặc": true,
}

func tokenizeSkillText(s string) []string {
	var out []string
	for _, tok := range strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsNumber(r)
	}) {
		if len([]rune(tok)) >= 2 && !skillStopwords[tok] {
			out = append(out, tok)
		}
	}
	return out
}

// RetrieveRelevantSkills retrieves only active, platform/tool-compatible skills whose
// metadata (Name, Description, Category) matches query via honest BM25 scoring.
// Candidate, stale, revoked, and archived skills are excluded by CatalogForTools.
func RetrieveRelevantSkills(query string, availableTools, availableToolsets []string, maxResults int, roots ...string) SkillRetrievalResult {
	if maxResults <= 0 {
		maxResults = 5
	}
	catalog := CatalogForTools(availableTools, availableToolsets, roots...)
	res := SkillRetrievalResult{
		Query:             query,
		Backend:           "metadata_bm25_honest_no_embeddings",
		TotalAvailable:    len(catalog),
		ApplicableMatches: []RetrievedSkill{},
	}
	qTokens := tokenizeSkillText(query)
	if len(qTokens) == 0 || len(catalog) == 0 {
		return res
	}

	// Deduplicate query terms
	qSet := map[string]bool{}
	var uniqueQ []string
	for _, t := range qTokens {
		if !qSet[t] {
			qSet[t] = true
			uniqueQ = append(uniqueQ, t)
		}
	}

	// Compute document token frequencies and corpus DF for honest BM25 scoring
	docTF := make([]map[string]int, len(catalog))
	docLen := make([]int, len(catalog))
	df := make(map[string]int)
	totalLen := 0
	for i, sk := range catalog {
		// Name tokens weighted 2x via repetition in metadata bag
		toks := append(tokenizeSkillText(sk.Name+" "+sk.Name+" "+sk.Category), tokenizeSkillText(sk.Description)...)
		tf := make(map[string]int, len(toks))
		for _, tok := range toks {
			tf[tok]++
		}
		for tok := range tf {
			df[tok]++
		}
		docTF[i] = tf
		docLen[i] = len(toks)
		totalLen += len(toks)
	}
	avgDL := float64(totalLen) / float64(len(catalog))
	if avgDL < 1 {
		avgDL = 1
	}
	const k1, b = 1.2, 0.75
	N := float64(len(catalog))

	var scored []RetrievedSkill
	for i, sk := range catalog {
		score := 0.0
		dl := float64(docLen[i])
		for _, qt := range uniqueQ {
			f := float64(docTF[i][qt])
			if f == 0 {
				continue
			}
			n := float64(df[qt])
			idf := math.Log(1.0 + (N-n+0.5)/(n+0.5))
			score += idf * (f * (k1 + 1.0)) / (f + k1*(1.0-b+b*(dl/avgDL)))
		}
		if score > 0 {
			scored = append(scored, RetrievedSkill{
				Skill: sk,
				Score: math.Round(score*1000) / 1000,
				Stage: StageApplicable,
			})
		}
	}
	sort.Slice(scored, func(i, j int) bool {
		if scored[i].Score != scored[j].Score {
			return scored[i].Score > scored[j].Score
		}
		return scored[i].Skill.Name < scored[j].Skill.Name
	})
	if len(scored) > maxResults {
		scored = scored[:maxResults]
	}
	// Detect symmetric conflicts across matched active skills so callers never silently assume precedence.
	idxByName := make(map[string]int, len(scored))
	for i, item := range scored {
		idxByName[strings.ToLower(strings.TrimSpace(item.Skill.Name))] = i
	}
	conflictSets := make([]map[string]bool, len(scored))
	addConflict := func(i, j int) {
		if i == j {
			return
		}
		if conflictSets[i] == nil {
			conflictSets[i] = map[string]bool{}
		}
		conflictSets[i][scored[j].Skill.Name] = true
		if conflictSets[j] == nil {
			conflictSets[j] = map[string]bool{}
		}
		conflictSets[j][scored[i].Skill.Name] = true
	}
	for i, item := range scored {
		for _, target := range item.Skill.ConflictsWith {
			if j, ok := idxByName[strings.ToLower(strings.TrimSpace(target))]; ok {
				addConflict(i, j)
			}
		}
	}
	for i := range scored {
		if len(conflictSets[i]) == 0 {
			continue
		}
		partners := make([]string, 0, len(conflictSets[i]))
		for p := range conflictSets[i] {
			partners = append(partners, p)
		}
		sort.Strings(partners)
		scored[i].HasConflict = true
		scored[i].ConflictWith = partners
	}
	res.ApplicableMatches = scored
	return res
}

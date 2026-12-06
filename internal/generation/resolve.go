package generation

import (
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/tapirtests/core/model"
)

var cyrillic = regexp.MustCompile("[А-Яа-яЁё]")
var missingResource = regexp.MustCompile("(?i)(несуществующ|отсутствующ|не найден|missing|non.?existent|not found)")
var lookupHint = regexp.MustCompile("(?i)(\\bid\\b|идентификатор|фильтр|списк|filter|collection|\\blist\\b)")

// A lookup of a missing resource can refer to an item URL or a filtered
// collection. Ask before accepting a model guess when both contracts fit.
func lookupQuestion(p *model.Project, in Input, selected string, v reply) string {
	if selected != "" || len(in.History) > 0 || v.Mode != "single" || !missingResource.MatchString(in.Message) || lookupHint.MatchString(in.Message) {
		return ""
	}
	req := p.Requests[model.RequestID(v.RequestID)]
	if req == nil {
		return ""
	}
	op, ok := req.Operation.(model.HTTPOperation)
	if !ok || op.Method != "GET" {
		return ""
	}
	base := strings.TrimRight(op.Path, "/")
	if i := strings.LastIndex(base, "/{"); i >= 0 && strings.HasSuffix(base, "}") {
		base = base[:i]
	}
	var items, lists []string
	for _, req := range p.Requests {
		o, ok := req.Operation.(model.HTTPOperation)
		if !ok || o.Method != "GET" {
			continue
		}
		path := strings.TrimRight(o.Path, "/")
		if path == base {
			for _, i := range req.Inputs {
				if strings.HasPrefix(i.Name, "query.") {
					lists = append(lists, o.Path)
					break
				}
			}
		}
		if tail, ok := strings.CutPrefix(path, base+"/"); ok && strings.HasPrefix(tail, "{") && strings.HasSuffix(tail, "}") && !strings.Contains(tail, "/") {
			items = append(items, o.Path)
		}
	}
	if len(items) == 0 || len(lists) == 0 {
		return ""
	}
	sort.Strings(items)
	sort.Strings(lists)
	if cyrillic.MatchString(in.Message) {
		return fmt.Sprintf("Проверить получение по ID (GET %s) или поиск по списку (GET %s)?", items[0], lists[0])
	}
	return fmt.Sprintf("Check lookup by ID (GET %s) or the filtered list (GET %s)?", items[0], lists[0])
}

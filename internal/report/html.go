package report

import (
	"encoding/json"
	"html/template"
	"io"
)

var page = template.Must(template.New("r").Funcs(template.FuncMap{
	"lower": func(s Status) string {
		return string(map[Status]string{Pass: "pass", Warn: "warn", Fail: "fail", Info: "info", Skip: "skip"}[s])
	},
	"n": func(m map[Status]int, s string) int { return m[Status(s)] },
	"pretty": func(v any) string {
		b, err := json.MarshalIndent(v, "", "  ")
		if err != nil {
			return ""
		}
		return string(b)
	},
}).Parse(`<!DOCTYPE html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>Databrain check · {{.Mode}}</title>
<style>
:root{--bg:#f7f8fa;--card:#fff;--ink:#14171f;--mute:#5b6270;--line:#e3e6eb;--pass:#16794c;--warn:#9a6200;--fail:#b42318;--info:#1d5fa8;--skip:#8a909b}
*{box-sizing:border-box}body{margin:0;font:14px/1.5 ui-sans-serif,system-ui,-apple-system,"Segoe UI",sans-serif;background:var(--bg);color:var(--ink)}
main{max-width:960px;margin:0 auto;padding:32px 20px 64px}
h1{font-size:20px;margin:0 0 4px}h2{font-size:15px;margin:28px 0 8px}
.mute{color:var(--mute)}.card{background:var(--card);border:1px solid var(--line);border-radius:8px}
.sum{display:flex;gap:8px;flex-wrap:wrap;margin:16px 0}.chip{border:1px solid var(--line);border-radius:999px;padding:2px 10px;background:var(--card)}
.row{display:grid;grid-template-columns:64px 1fr;gap:12px;padding:10px 14px;border-top:1px solid var(--line)}.row:first-child{border-top:0}
.st{font-weight:600;font-size:12px}.pass{color:var(--pass)}.warn{color:var(--warn)}.fail{color:var(--fail)}.info{color:var(--info)}.skip{color:var(--skip)}
.fix{margin-top:4px}details{margin-top:6px}pre{margin:6px 0 0;padding:8px;background:var(--bg);border:1px solid var(--line);border-radius:6px;overflow:auto;font-size:12px}
.note{margin-top:24px;padding:12px 14px}
</style></head><body><main>
<h1>Databrain check · {{.Mode}}</h1>
<div class="mute">{{.Tool}} {{.ToolVersion}} · {{.StartedAt.Format "2006-01-02 15:04 UTC"}} · {{.DurationMS}} ms</div>
<div class="sum">
<span class="chip pass">{{n .Summary "PASS"}} pass</span><span class="chip warn">{{n .Summary "WARN"}} warn</span>
<span class="chip fail">{{n .Summary "FAIL"}} fail</span><span class="chip info">{{n .Summary "INFO"}} info</span><span class="chip skip">{{n .Summary "SKIP"}} skipped</span>
</div>
{{range .Sections}}<h2>{{.Name}}</h2><div class="card">
{{range .Checks}}<div class="row"><div class="st {{lower .Status}}">{{.Status}}</div><div><div><b>{{.Title}}</b></div>
{{if .Detail}}<div>{{.Detail}}</div>{{end}}{{if .Fix}}<div class="fix mute">Fix: {{.Fix}}</div>{{end}}
{{if .Data}}<details><summary class="mute">Details</summary><pre>{{pretty .Data}}</pre></details>{{end}}</div></div>
{{end}}</div>{{end}}
<div class="card note mute">This report was made on your machine. The tool only reads: it never changes your data or settings, and it sends nothing anywhere. Passwords, keys and tokens are never written here. Read it first, then share report.json with your Databrain contact if you want to.</div>
</main></body></html>`))

func writeHTML(w io.Writer, r *Report) error { return page.Execute(w, r) }

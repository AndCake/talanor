package server

// The dashboard's markup (styles in webassets/dashboard.css, behaviour in
// webassets/dashboard.mjs).
const dashTemplates = `
{{define "page"}}<div class="db" id="db" data-prefix="{{.Prefix}}" data-csrf="{{.CSRF}}" data-tz="{{.TZ}}"{{if and (not .TZSet) .CalendarOn}} data-tz-auto="1"{{end}}>
<section class="db-hero">
<div class="db-hero-main">
<div class="db-when"><span class="db-when-bar" aria-hidden="true"></span><span id="db-date">{{.Date}}</span> · <span id="db-clock">{{.Clock}}</span></div>
<h1 class="db-hello">{{.Greeting}}</h1>
<div id="db-facts">{{template "facts" .Live}}</div>
{{if .Search}}<form class="db-search" role="search" method="get" action="{{.Prefix}}/index.php/apps/search/" autocomplete="off">
<svg viewBox="0 0 24 24" aria-hidden="true"><circle cx="11" cy="11" r="6.5"/><path d="m16 16 4.5 4.5"/></svg>
<input type="search" name="q" id="db-q" placeholder="Search files, mail, chat, contacts, events…" aria-label="Search everything" aria-controls="db-results" aria-expanded="false" aria-autocomplete="list" role="combobox">
<kbd aria-hidden="true">/</kbd>
<div class="db-results" id="db-results" role="listbox" hidden></div>
</form>{{end}}
</div>
<div class="db-orb" aria-hidden="true">{{mark}}</div>
</section>
<section class="db-create-wrap" aria-labelledby="db-create-h"><h2 class="db-eyebrow" id="db-create-h">Create new</h2><div class="db-create">
{{range .Create}}{{if .Post}}<form method="post" action="{{$.Prefix}}/index.php/apps/files/new"><input type="hidden" name="csrf" value="{{$.CSRF}}"><input type="hidden" name="type" value="{{.Type}}"><input type="hidden" name="dir" value="/">
<button class="db-qa" style="--qc:{{css .Color}}"><svg viewBox="0 0 24 24" aria-hidden="true">{{safeIcon .Icon}}</svg><span>{{.Label}}</span></button></form>
{{else}}<a class="db-qa" href="{{.Href}}" style="--qc:{{css .Color}}"><svg viewBox="0 0 24 24" aria-hidden="true">{{safeIcon .Icon}}</svg><span>{{.Label}}</span></a>
{{end}}{{end}}<form method="post" enctype="multipart/form-data" action="{{.UploadURL}}" class="db-upload"><label class="db-qa" style="--qc:var(--t-muted)" tabindex="0"><input type="file" name="file" multiple class="vh" tabindex="-1"><svg viewBox="0 0 24 24" aria-hidden="true">{{uploadIcon}}</svg><span>Upload</span></label><noscript><button class="btn light">Upload</button></noscript></form>
</div></section>
<div id="db-live">{{template "live" .Live}}</div>
</div>{{end}}

{{define "live"}}<div class="db-live-wrap{{if .Quiet}} quiet{{end}}">
<div class="db-cols">
<div class="db-col db-left">
{{with .Today}}{{template "today" .}}{{end}}
{{with .Notes}}{{template "notes" .}}{{end}}
</div>
<div class="db-col db-right">
{{if .Mods}}<div class="db-mods">{{range .Mods}}{{template "mod" .}}{{end}}</div>{{end}}
{{with .Files}}{{template "files" .}}{{end}}
<div class="db-pair">
{{with .Storage}}{{template "storage" .}}{{end}}
{{with .System}}{{template "system" .}}{{end}}
</div>
</div>
</div>
</div>{{end}}

{{define "facts"}}<div class="db-facts{{if .Quiet}} quiet{{end}}">{{range .Facts}}<a class="db-fact{{if .Live}} live{{end}}{{if .Warn}} warn{{end}}" href="{{.Href}}">{{if .Live}}<span class="db-pulse" aria-hidden="true"></span>{{else}}<b>{{.N}}</b> {{end}}{{.Text}}</a>{{else}}<span class="db-fact calm">All quiet. Nothing new.</span>{{end}}</div>{{end}}

{{define "today"}}<article class="card db-card db-today">
<div class="db-hd"><h2>Today</h2>{{if .Calendar}}<a class="db-more" href="{{.CalHref}}">Calendar</a>{{end}}</div>
{{if .Calendar}}{{if .Events}}<ol class="db-tl">
{{range $i, $e := .Events}}{{if eq $i $.NowAt}}<li class="db-now" aria-label="Now, {{$.Clock}}"><span>Now {{$.Clock}}</span></li>{{end}}<li class="db-ev{{if .Past}} past{{end}}{{if .Now}} now{{end}}{{if .Next}} next{{end}}" style="--ec:{{css .Color}}">
<a class="db-ev-main" href="{{.Href}}"><span class="db-ev-t">{{.Time}}</span><span class="db-ev-b"><b>{{.Title}}</b>{{if or .Sub .In}}<span>{{if .Now}}Now · {{end}}{{.Sub}}{{if and .Sub .In}} · {{end}}{{.In}}</span>{{end}}</span><span class="db-ev-dot" aria-hidden="true"></span></a>
{{if .Join}}{{if not .Past}}<a class="btn db-join" href="{{.Join}}" target="_blank" rel="noopener noreferrer">Join</a>{{end}}{{end}}
</li>{{end}}{{if eq (len .Events) .NowAt}}<li class="db-now" aria-label="Now, {{.Clock}}"><span>Now {{.Clock}}</span></li>{{end}}
</ol>{{if eq .Remaining 0}}<p class="db-empty">Nothing else today.{{with .Next}} Next: <a href="{{.Href}}">{{.Title}}</a>, {{.Time}}.{{end}}</p>{{end}}
{{else}}<p class="db-empty">No events today.{{with .Next}} Next: <a href="{{.Href}}">{{.Title}}</a>, {{.Time}}.{{end}}</p>{{end}}{{end}}
{{if .TasksOn}}<div class="db-sub">Due</div>
{{if .Tasks}}<ul class="db-tasks">{{range .Tasks}}<li class="db-task">
<input type="checkbox" id="t-{{.Col}}-{{.URI}}" data-col="{{.Col}}" data-uri="{{.URI}}"{{if .ReadOnly}} disabled title="This list is read only"{{end}}>
<label for="t-{{.Col}}-{{.URI}}"><span class="tt">{{.Title}}</span><span class="db-due{{if .Overdue}} late{{end}}">{{.Due}}</span></label>
<a class="db-list" href="{{.Href}}" title="Open in Tasks">{{.List}}</a></li>{{end}}</ul>
{{if .More}}<p class="db-empty"><a href="{{.TasksHref}}">{{.More}} more due</a></p>{{end}}
{{else}}<p class="db-empty">Nothing due. Nice.</p>{{end}}{{end}}
</article>{{end}}

{{define "mod"}}<article class="card db-card db-mod" id="db-{{.ID}}">
<div class="db-hd"><h2>{{.Title}}</h2>{{with .Badge}}<span class="db-badge">{{.}}</span>{{end}}<a class="db-more" href="{{.Href}}">{{.LinkText}}</a></div>
{{with .Live}}<a class="db-livebox" href="{{$.LiveHref}}"><span class="db-pulse" aria-hidden="true"></span><span class="db-livebox-t"><b>{{.Title}}</b>{{with .Text}}<span>{{.}}</span>{{end}}</span><span class="db-livebox-b">{{.Button}}</span></a>{{end}}
{{if .Items}}<div class="db-rows">{{range .Items}}<a class="db-row{{if .Unread}} unread{{end}}" href="{{.Href}}">
{{if .Initials}}<span class="db-av" style="--ac:{{css .Color}}" aria-hidden="true">{{.Initials}}</span>{{else if .Icon}}<span class="db-ic" aria-hidden="true"><svg viewBox="0 0 24 24">{{.Icon}}</svg></span>{{else}}<span class="db-mk" aria-hidden="true">{{.Mark}}</span>{{end}}
<span class="db-row-b"><span class="db-row-h"><b>{{.Title}}</b>{{with .Time}}<span class="db-time">{{.}}</span>{{end}}</span>{{with .Text}}<span class="db-row-t">{{.}}</span>{{end}}</span></a>{{end}}</div>
{{else if .Err}}<p class="db-empty">{{.Err}}</p>{{else if not .Live}}<p class="db-empty">{{.Empty}}</p>{{end}}
</article>{{end}}

{{define "files"}}<article class="card db-card db-files">
<div class="db-hd"><h2>Recent files</h2><a class="db-more" href="{{.All}}">All files</a></div>
{{if .Files}}<div class="db-ftiles">{{range .Files}}<a class="db-ft" href="{{.Href}}">
<span class="db-fprev k-{{.Kind}}" aria-hidden="true">{{if .Thumb}}<img src="{{.Thumb}}" alt="" loading="lazy">{{else}}<i></i><i></i><i></i><i></i>{{end}}</span>
<span class="db-fname">{{.Name}}</span><span class="db-fsub">{{.Sub}}</span></a>{{end}}</div>
{{else}}<p class="db-empty">No files yet. Upload some or create a document.</p>{{end}}
</article>{{end}}

{{define "notes"}}<article class="card db-card db-notes">
<div class="db-hd"><h2>Notifications</h2>{{if .Unread}}<span class="db-badge">{{.Unread}} unread</span>{{end}}<a class="db-more" href="{{.All}}">All</a></div>
{{if .Items}}<div class="db-rows">{{range .Items}}<a class="db-row{{if .Unread}} unread{{end}}" href="{{.Href}}"><span class="db-ic" aria-hidden="true"><svg viewBox="0 0 24 24">{{.Icon}}</svg></span>
<span class="db-row-b"><span class="db-row-h"><span class="db-row-s">{{.Subject}}</span><span class="db-time">{{.When}}</span></span></span></a>{{end}}</div>
{{else}}<p class="db-empty">You’re all caught up.</p>{{end}}
</article>{{end}}

{{define "storage"}}<article class="card db-card db-storage">
<div class="db-hd"><h2>Storage</h2></div>
<div class="db-stbody">
<div class="db-ring"><svg viewBox="0 0 140 140" aria-hidden="true"><circle class="r-bg" cx="70" cy="70" r="58"/>{{if .FilesDash}}<circle class="r-a" cx="70" cy="70" r="58" stroke-dasharray="{{.FilesDash}}"/><circle class="r-b" cx="70" cy="70" r="58" stroke-dasharray="{{.OtherDash}}" stroke-dashoffset="{{.OtherOffset}}"/>{{end}}</svg>
<div class="db-ring-t">{{if .Unlimited}}<b>{{.Used}}</b><span>used</span>{{else}}<b>{{.Percent}}%</b><span>of {{.Total}}</span>{{end}}</div></div>
<ul class="db-legend">
<li><i class="a"></i><span>Files</span><b>{{.Files}}</b></li>
<li><i class="b"></i><span>Mail and apps</span><b>{{.Other}}</b></li>
<li class="dim"><i class="c"></i><span>Trash and versions</span><b>{{.History}}</b></li>
{{if .Unlimited}}<li class="dim"><i class="d"></i><span>No limit · disk</span><b>{{.Total}}</b></li>{{end}}
</ul></div>
</article>{{end}}

{{define "system"}}<article class="card db-card db-system" data-stats="{{.StatsURL}}">
<div class="db-hd"><h2>System</h2><span class="db-tag">Admin</span><a class="db-more" href="{{.Admin}}">Administration</a></div>
<div class="db-rows">
<a class="db-row db-check" href="{{.BackupHref}}"><i class="{{if .BackupOK}}ok{{else}}todo{{end}}" aria-hidden="true"></i><span class="db-row-b"><span class="db-row-h"><b>Backups</b><span class="db-time">{{.Backup}}</span></span></span></a>
{{if .CertsOn}}<a class="db-row db-check" href="{{.Admin}}/certificates"><i class="{{if .CertsOK}}ok{{else}}todo{{end}}" aria-hidden="true"></i><span class="db-row-b"><span class="db-row-h"><b>Certificates</b><span class="db-time">{{.Certs}}</span></span></span></a>{{end}}
{{if not .BaseURLSet}}<a class="db-row db-check" href="{{.SettingsHref}}"><i class="todo" aria-hidden="true"></i><span class="db-row-b"><span class="db-row-h"><b>Server address</b><span class="db-time">Not set</span></span></span></a>{{end}}
{{if not .MailOK}}<a class="db-row db-check" href="{{.MailHref}}"><i class="todo" aria-hidden="true"></i><span class="db-row-b"><span class="db-row-h"><b>Outgoing email</b><span class="db-time">Not set up</span></span></span></a>{{end}}
{{if eq .Todo 0}}<div class="db-row db-check"><i class="ok" aria-hidden="true"></i><span class="db-row-b"><span class="db-row-h"><b>Checklist</b><span class="db-time">All set</span></span></span></div>{{end}}
</div>
<div class="db-meters">
<div class="db-meter"><div class="db-meter-h"><span>CPU</span><b class="db-cpu">–</b></div><svg class="db-spark" viewBox="0 0 120 32" preserveAspectRatio="none" aria-hidden="true"><polyline points=""/></svg></div>
<div class="db-meter"><div class="db-meter-h"><span>Disk free</span><b>{{.DiskFree}}</b></div><div class="db-bar"><i style="width:{{.DiskPercent}}%"></i></div><div class="db-meter-s">{{.DiskUsed}} used</div></div>
</div>
</article>{{end}}
`

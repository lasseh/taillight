{{ .LogDataBegin }}
# {{ .FeedTitle }} — incident-window data block
Window: {{ .PeriodStart.Format "2006-01-02 15:04 UTC" }} → {{ .PeriodEnd.Format "2006-01-02 15:04 UTC" }} ({{ .PeriodLabel }})
{{- if .IsScoped }}
Scope: {{ .ScopeLabel }}
{{- end }}

Severity legend: 0=emerg 1=alert 2=crit 3=err 4=warn 5=notice 6=info 7=debug.
The Severity Comparison block reports rates extrapolated to per-day so this window is comparable to the 7-day baseline; raw counts elsewhere are exact events within the window.

## Top Event Signatures in this window (by volume, max 25)
Each signature is the RFC 5424 MSGID when present, otherwise a normalized message template. Long templates are truncated with `…` for readability; the full text is in the sample messages below. Sample messages are verbatim log text — use them to ground your interpretation; do not invent details that aren't in them. Each sample is bound to the host on its line; the per-signature host distribution is the authoritative list of which hosts fired the signature, and the samples may only cover a subset of those hosts.
{{- if index .Unavailable "top_msgid_samples" }}
_Sample messages are unavailable for this run (the lookup failed). Interpret the signatures from their names and counts only._
{{- end }}
{{- if index .Unavailable "juniper_refs" }}
_Juniper reference descriptions are unavailable for this run (the lookup failed)._
{{- end }}
{{ range .TopMsgIDs -}}
- `{{ truncate (sanitize .MsgID) 80 }}` — {{ .Count }} events{{ if .HostCount }} · {{ .HostCount }} host{{ if gt .HostCount 1 }}s{{ end }}{{ if .TopHosts }} (top: {{ range $i, $h := .TopHosts }}{{ if $i }}, {{ end }}`{{ truncate (sanitize $h.Hostname) 64 }}` ({{ $h.Count }}){{ end }}){{ end }}{{ end }} · severity mix: {{ range $sev, $cnt := .SeverityCounts }}{{ severityLabel $sev }}={{ $cnt }} {{ end }}
{{- if index $.JuniperRefs .MsgID }}
  - **Description:** {{ (index $.JuniperRefs .MsgID).Description }}
  {{- if (index $.JuniperRefs .MsgID).Cause }}
  - **Cause:** {{ (index $.JuniperRefs .MsgID).Cause }}
  {{- end }}
  {{- if (index $.JuniperRefs .MsgID).Action }}
  - **Action:** {{ (index $.JuniperRefs .MsgID).Action }}
  {{- end }}
{{- end }}
{{- if .Samples }}
  - **Samples:**
  {{- range .Samples }}
    - {{ .ReceivedAt.Format "15:04:05" }} `{{ truncate (sanitize .Hostname) 64 }}` ({{ severityLabel .Severity }}): `{{ sanitize .Message }}`
  {{- end }}
{{- end }}
{{ end }}
{{- if index .Unavailable "volume_timeline" }}
## Volume Timeline
_Unavailable — this lookup failed for this run. Do not read it as "no volume."_
{{ else if .VolumeSparkline }}
## Volume Timeline ({{ .VolumeBucketLabel }} per cell, across the incident window)
- Total: `{{ .VolumeSparkline }}`
- Errors (sev ≤ 3): `{{ .ErrorSparkline }}`
{{- if .VolumePeaks }}
- Peaks: {{ join .VolumePeaks "; " }}
{{- end }}
{{ end }}
## Severity Comparison (this window's rate per day vs 7-day daily average)
{{ range .SeverityComparison.Levels -}}
- {{ .Label }} (sev {{ .Severity }}): current={{ printf "%.1f" .Current }}/day equiv · baseline={{ printf "%.1f" .BaselineAvg }}/day · change={{ if .BaselineAvg }}{{ printf "%+.1f" .ChangePct }}%{{ else }}no baseline{{ end }}
{{ end }}
{{- if index .Unavailable "top_programs" }}
## Top Programs
_Unavailable — this lookup failed for this run. Do not read it as "no program activity."_
{{- else if .TopPrograms }}
## Top Programs in this window (srvlog programname; max 10)
{{ range .TopPrograms -}}
- `{{ truncate (sanitize .Programname) 64 }}` — {{ .Count }} events ({{ .ErrorCount }} severity ≤ 3) · severity mix: {{ range $sev, $cnt := .SeverityCounts }}{{ severityLabel $sev }}={{ $cnt }} {{ end }}
{{ end }}
{{- end }}
{{- if index .Unavailable "top_facilities" }}
## Top Facilities
_Unavailable — this lookup failed for this run. Do not read it as "no facility activity."_
{{- else if .TopFacilities }}
## Top Facilities in this window (syslog facility; max 8)
{{ range .TopFacilities -}}
- `{{ .Label }}` (facility {{ .Facility }}) — {{ .Count }} events ({{ .ErrorCount }} severity ≤ 3)
{{ end }}
{{- end }}
{{- if not .IsScoped }}
{{- if index .Unavailable "top_error_hosts" }}
## Hosts with Most Errors in this window
_Unavailable — this lookup failed for this run. Do not read it as "no host had errors."_
{{- else if .TopErrorHosts }}
## Hosts with Most Errors in this window (severity ≤ 3, max 15)
{{ range .TopErrorHosts -}}
- `{{ truncate (sanitize .Hostname) 64 }}` — {{ .Count }} errors · top msgid: `{{ truncate (sanitize .TopMsgID) 80 }}`
{{ end }}
{{- end }}
{{- end }}
{{- if index .Unavailable "new_msgids" }}
## New Event Signatures
_Unavailable — this lookup failed for this run. Do not read it as "no new signatures."_
{{- else if .NewMsgIDs }}
## New Event Signatures (not seen in the 7 days prior to this window{{ if .NewMsgIDsOmitted }}; {{ add (len .NewMsgIDs) .NewMsgIDsOmitted }} in total, the {{ len .NewMsgIDs }} with the most severe first-observed sample shown{{ end }})
{{ if index .Unavailable "new_msgid_samples" -}}
_First-observed samples are unavailable for this run (the lookup failed)._
{{ end -}}
{{ range .NewMsgIDs -}}
- `{{ truncate (sanitize .) 80 }}`{{ if index $.JuniperRefs . }} — {{ (index $.JuniperRefs .).Description }}{{ if (index $.JuniperRefs .).Cause }} · Cause: {{ (index $.JuniperRefs .).Cause }}{{ end }}{{ end }}
{{- if index $.NewMsgIDSamples . }}
  - **First observed:** {{ (index $.NewMsgIDSamples .).ReceivedAt.Format "15:04:05" }} on `{{ truncate (sanitize (index $.NewMsgIDSamples .).Hostname) 64 }}` ({{ severityLabel (index $.NewMsgIDSamples .).Severity }}): `{{ sanitize (index $.NewMsgIDSamples .).Message }}`
{{- end }}
{{ end }}
{{- if .NewMsgIDsOmitted -}}
- _{{ .NewMsgIDsOmitted }} more new signatures are not shown._
{{ end }}
{{- else }}
## New Event Signatures
_None in this window._
{{- end }}
{{- if not .IsScoped }}
{{ if index .Unavailable "event_clusters" }}
## Cross-Host Event Clusters
_Unavailable — this lookup failed for this run. Do not read it as "no clusters."_
{{- else if .EventClusters }}
## Cross-Host Event Clusters (5-minute windows in this incident period; ≥2 hosts firing the same msgid; max 8, at most 3 windows per msgid)
{{ range .EventClusters -}}
- {{ .Bucket.Format "2006-01-02 15:04 UTC" }} — {{ .Total }} events across {{ .HostCount }} hosts [{{ capNames .Hosts .HostCount 64 }}]; msgids: [{{ capNames .MsgIDs .MsgIDCount 60 }}]
{{ end }}
{{- else }}
## Cross-Host Event Clusters
_None in this window._
{{- end }}
{{- end }}
{{ .LogDataEnd }}

---
Write the triage now, following the section order and rules from the system message. Do not echo this data block. Do not include any preamble before the Verdict. The responder is reading this under time pressure — keep it tight.

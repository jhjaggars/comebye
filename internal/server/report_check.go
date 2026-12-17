package server

import (
	"strings"

	"github.com/jhjaggars/comebye/internal/ledger"
	reportpkg "github.com/jhjaggars/comebye/internal/report"
)

// The report check: `comebye report` asks the hub to check a final report
// ("check": true) and the hub refuses one with a section missing or a
// decisions section it cannot read (report.Refusals), recording nothing.
// `comebye report --as-is` ("as_is": true) always goes through, and the
// requester's notice says it was sent as is. A request with neither (an
// older client) is recorded as before. The host setting report_check: off
// turns the hub's check off.

// normalizeReportCheck keeps "off" and drops anything else: on is the
// default.
func normalizeReportCheck(v string) string {
	if strings.ToLower(strings.TrimSpace(v)) == "off" {
		return "off"
	}
	return ""
}

// reportCheckOn: the hub checks reports that ask for it (on unless set off).
func (s *Server) reportCheckOn() bool {
	return s.settings == nil || s.settings.get().ReportCheck != "off"
}

// landingReport says whether a report from the entry's worker now is its
// landing report, which the land prompt asks for without a decisions
// section: it is landing, or it landed and this is that turn's report.
func landingReport(e ledger.Entry) bool {
	return e.Status == ledger.Landing || (e.Status == ledger.Landed && (e.AwaitLandReport || e.AwaitIdle))
}

// reportRefusals is what stops the worker's report, nil to record it.
// fieldDecisions: the decisions come as fields, so the text's section is
// neither required nor read.
func (s *Server) reportRefusals(agentID, text string, fieldDecisions bool) []string {
	if !s.reportCheckOn() {
		return nil
	}
	e, ok := s.ledger.ByAgent(agentID)
	if !ok {
		return nil // not a worker: the report route says so
	}
	return reportpkg.RefusalsWith(text, landingReport(e), fieldDecisions)
}

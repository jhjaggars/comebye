package server

import "strings"

// Which model may read an agent's text (activity summaries, plan
// h90faa797c101 slice Q2). The hub decides for every call, from the labels as
// they are at that moment, which side the agent's text is on:
//
//	host, model and project        counts as   goes to
//	all three labelled personal    personal    the homelab, then Haiku on the hub while the homelab is down
//	any of them labelled work      work        the homelab, no fallback
//	any unlabelled, or no labels   work        the homelab, no fallback
//
// This is the hub's own rule that unlabelled counts as work (labels.go), with
// the project counted too. Each side has its model in the settings
// (summaries.personal and summaries.work: homelab, haiku or none). A side set
// to none is not summarised; neither is the work side set to haiku: Haiku on
// the hub would be a new place for a work agent's text, and that needs a
// slice that was dropped.

// Models a side's summaries may go to.
const (
	summaryHomelab = "homelab"
	summaryHaiku   = "haiku"
	summaryNone    = "none"
)

// summaryModels are the values a side's model setting may take.
var summaryModels = []string{summaryHomelab, summaryHaiku, summaryNone}

// summaryTrust is the side an agent's text is on, and why, from labels (nil:
// there is no labels file) and the agent's host, kind, model and project. kind
// "" is an agent whose kind is not known: its model counts as unlabelled.
func summaryTrust(l *Labels, host, kind, model, project string) (Side, string) {
	if l == nil {
		return SideWork, "there are no labels, so every agent counts as work"
	}
	if side, why := l.sideOf(host, kind, model); side != SidePersonal {
		return SideWork, why
	}
	project = strings.TrimSpace(project)
	switch ps, ok := l.Projects[project]; {
	case project == "":
		return SideWork, "the project is not known, which counts as work"
	case !ok:
		return SideWork, l.projectWords(project) + ", which counts as work"
	case ps != SidePersonal:
		return SideWork, "project " + project + " is labelled work"
	}
	return SidePersonal, "host, model and project are all labelled personal"
}

// summaryRoute is where one call for an agent on side goes: summaryHomelab or
// summaryHaiku, or "" with the reason it is not sent. personal and work are
// the sides' model settings; homelabUp says the homelab may be tried now
// (configured, and not backing off after failures); homelabSet says it is
// configured at all.
func summaryRoute(side Side, personal, work string, homelabSet, homelabUp bool) (string, string) {
	if side == SidePersonal {
		switch personal {
		case summaryNone:
			return "", "the personal side is set to none"
		case summaryHaiku:
			return summaryHaiku, ""
		}
		switch {
		case homelabUp:
			return summaryHomelab, ""
		case homelabSet:
			return summaryHaiku, "" // the fallback while the homelab is down
		}
		return "", "no homelab endpoint is configured on the hub"
	}
	switch work {
	case summaryNone:
		return "", "the work side is set to none"
	case summaryHaiku:
		return "", "the work side is set to haiku, which work agents may not use: they are not summarised"
	}
	switch {
	case homelabUp:
		return summaryHomelab, ""
	case homelabSet:
		return "", "the homelab is down; work agents wait for it (no fallback)"
	}
	return "", "no homelab endpoint is configured on the hub"
}

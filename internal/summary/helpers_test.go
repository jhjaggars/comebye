package summary

import (
	"time"

	"github.com/jhjaggars/comebye/internal/transcript"
)

var now = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

// at is the RFC 3339 time min minutes before now.
func at(min int) string { return now.Add(-time.Duration(min) * time.Minute).Format(time.RFC3339Nano) }

func owner(min int, text string) transcript.Message {
	return transcript.Message{Kind: "user", Origin: "user", Time: at(min), Text: text}
}

func typed(min int, origin, text string) transcript.Message {
	return transcript.Message{Kind: "user", Origin: origin, Time: at(min), Text: text}
}

func agent(min int, text string) transcript.Message {
	return transcript.Message{Kind: "assistant", Time: at(min), Text: text}
}

func tool(min int, name, args string) transcript.Message {
	return transcript.Message{Kind: "tool", Time: at(min), Tool: name, Args: args, Result: "ok"}
}

func failed(min int, name, args, result string) transcript.Message {
	return transcript.Message{Kind: "tool", Time: at(min), Tool: name, Args: args, Result: result, Err: true}
}

func note(min int, text string) transcript.Message {
	return transcript.Message{Kind: "note", Time: at(min), Note: text}
}

// fakeKey is a made-up token in a shape archive.Mask knows, built in pieces
// so that no scanner mistakes the source for a leak.
var fakeKey = "gh" + "p_" + "Zq7Xw3Vb9Nm2Lk5Jh8Gf4Ds6Aa1Qp0Wo"

// brief is a made-up handoff brief.
const brief = `You are a worker agent on acme, handed this task by planner-1.

## Your task

# S2: CSV export for invoices (plan p1, slice 2 of 3)

## Intent

Let the owner download the invoices page as a CSV file, one row per invoice, with the totals the page shows.

## Spec

- Add an export button next to the filters.
- The file is named invoices-YYYY-MM-DD.csv.
- A long spec goes on here so that the brief is long enough to be recognised as one, as real ones are.
`

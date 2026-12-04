package salary

import (
	"context"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// journalOutcomes counts salary journal entries by how their posting attempt
// ended: posted, failed, or pending (still being posted by another request,
// or Vmedis may have saved it: it is looked up before being sent again).
var journalOutcomes, _ = otel.Meter("github.com/turfaa/apotek-hris/internal/salary").Int64Counter(
	"hris.salary.journal.entries",
	metric.WithDescription("Salary journal entries posted to Vmedis, by outcome."),
	metric.WithUnit("{entry}"),
)

func recordJournalOutcome(ctx context.Context, status string) {
	journalOutcomes.Add(ctx, 1, metric.WithAttributes(attribute.String("status", status)))
}

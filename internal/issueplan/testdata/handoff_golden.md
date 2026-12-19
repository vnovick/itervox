# Approved plan

The operator approved this plan (revision 3) for DEMO-12 before this run. Follow it. Where the code shows a step is wrong or incomplete, do what the code needs and say in your own handoff which step you changed and why.

The planner had no checkout of the repository and planned from the issue text alone: check every file it names.

## Summary

Round totals to the cent once, on the order total.

## Steps

1. **Round once, on the total** (size S)
   Drop the per-line rounding.
   Keep the half-even rule.
   Files: `internal/money/round.go`, `internal/money/round_test.go`

2. **Same rounding in the receipt** (size M, changes shared code)
   Files: `web/src/receipt/Total.tsx`

3. **Document the rule**

## Flow

- Cart → Rounding (changed) (totals)
- Rounding (changed) → Receipt (new) [new]

## Decisions

- Round half up or half even?
  Decision: half even

- Show the unrounded total?
  Decision: no (the planner's recommendation; the operator did not choose)

- Which currencies?
  Decision: not decided: choose the safest option and say which in your handoff

## Assumptions

- Totals are in minor units.

## Risks

- Old receipts show other totals.

## Done means

Run these and report the results in your handoff:

- `go test ./internal/money/...`
- `pnpm test 'receipt'`

## Operator guidance given to the planner

Keep it to the money package.

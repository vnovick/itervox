import assert from 'node:assert/strict';
import { describe, it } from 'node:test';
import {
  RequestTracker,
  actionsFor,
  draftDetail,
  noIcons,
  notificationText,
  plainText,
  requestKey,
  scopeCanAnswer,
  statusBarView,
  waitedFor,
} from '../needsYou';
import { readNeedsYou, readStateNeedsYou, readSummary, type NeedsYouRow } from '../summary';
import { SAMPLE_NOW, ago } from './sample';

const row = (over: Partial<NeedsYouRow> = {}): NeedsYouRow => ({
  kind: 'question',
  identifier: 'DEMO-4',
  sessionId: 'session-4',
  summary: 'Which of the two formats should stay?',
  waitingSince: ago(90_000),
  ...over,
});

describe('readSummary', () => {
  it('reads the counts and the Needs you rows', () => {
    const sum = readSummary({
      etag: 'abc',
      projectName: 'demo',
      counts: { running: 3, retrying: 1, inputRequired: 2 },
      needsYou: [
        {
          kind: 'question',
          identifier: 'DEMO-4',
          summary: 'Which format?',
          waitingSince: ago(90_000),
        },
        { kind: 'approval', identifier: 'DEMO-7', title: 'Deploy', summary: 'Run `make deploy`?' },
      ],
    });
    assert.deepEqual(sum, {
      projectName: 'demo',
      running: 3,
      waiting: 2,
      needsYou: [
        {
          kind: 'question',
          identifier: 'DEMO-4',
          title: undefined,
          sessionId: undefined,
          summary: 'Which format?',
          waitingSince: ago(90_000),
        },
        {
          kind: 'approval',
          identifier: 'DEMO-7',
          title: 'Deploy',
          sessionId: undefined,
          summary: 'Run `make deploy`?',
          waitingSince: undefined,
        },
      ],
    });
  });

  it('keeps a row of a kind it does not know, as "other", and drops rows without an identifier', () => {
    const rows = readNeedsYou([
      { kind: 'deploy-gate', identifier: 'DEMO-9', summary: 'Ship it?' },
      { kind: 'question', summary: 'no identifier' },
      'not a row',
      { kind: 'question', identifier: 'DEMO-4' },
    ]);
    assert.deepEqual(
      rows.map((r) => [r.kind, r.identifier, r.summary]),
      [
        ['other', 'DEMO-9', 'Ship it?'],
        ['question', 'DEMO-4', ''],
      ],
    );
  });

  it('counts at least the rows it holds, and refuses what is not a summary', () => {
    assert.equal(readSummary({ counts: {}, needsYou: [row()] })?.waiting, 1);
    assert.equal(readSummary({ counts: { inputRequired: 25 }, needsYou: [row()] })?.waiting, 25);
    for (const bad of [null, [], 'x', { needsYou: [] }, { counts: [] }])
      assert.equal(readSummary(bad), null);
  });

  it('reads the whole lane from a state snapshot', () => {
    assert.deepEqual(
      readStateNeedsYou({
        running: [],
        needsYou: [{ kind: 'approval', identifier: 'A-1', summary: 's' }],
      })?.map((r) => r.identifier),
      ['A-1'],
    );
    assert.deepEqual(readStateNeedsYou({ running: [] }), []);
    assert.equal(readStateNeedsYou({ counts: {} }), null);
  });
});

describe('RequestTracker', () => {
  it('reports what was waiting at the first read once, then only new requests', () => {
    const t = new RequestTracker();
    const a = row();
    const b = row({ identifier: 'DEMO-7', kind: 'approval', summary: 'Run it?' });
    assert.deepEqual(t.update([a]), { first: true, fresh: [a] });
    assert.deepEqual(t.update([a]), { first: false, fresh: [] });
    assert.deepEqual(t.update([a, b]), { first: false, fresh: [b] });
    // DEMO-4 answered, then asks again: a new request.
    assert.deepEqual(t.update([b]), { first: false, fresh: [] });
    const again = row({ waitingSince: ago(1_000), summary: 'And the colour?' });
    assert.deepEqual(t.update([b, again]), { first: false, fresh: [again] });
  });

  it('tells two requests on one issue apart, and the same one in two reads alike', () => {
    assert.equal(requestKey(row()), requestKey(row({ title: 'A new title' })));
    assert.notEqual(requestKey(row()), requestKey(row({ kind: 'approval' })));
    assert.notEqual(requestKey(row()), requestKey(row({ waitingSince: ago(5_000) })));
  });
});

describe('notification text', () => {
  it('says who waits and on what, per kind', () => {
    assert.equal(notificationText(row()), 'DEMO-4 asks: Which of the two formats should stay?');
    assert.equal(
      notificationText(row({ kind: 'approval', summary: 'Run `terraform apply`?' })),
      'DEMO-4 waits for your approval: Run `terraform apply`?',
    );
    assert.equal(
      notificationText(row({ kind: 'pipeline-change', summary: '.github/workflows/ci.yml' })),
      'DEMO-4 holds a push that changes pipeline files: .github/workflows/ci.yml',
    );
    assert.equal(notificationText(row({ summary: '' })), 'DEMO-4 has a question for you.');
    assert.equal(notificationText(row({ kind: 'other', summary: '' })), 'DEMO-4 waits on you.');
  });

  it('never carries a link the editor would make clickable', () => {
    const evil =
      'Click [here](command:workbench.action.terminal.sendSequence?%7B%7D) or [this](https://example.com)';
    const text = plainText(evil);
    assert.ok(!/\]\(/.test(text), text);
    // The pattern VS Code's notifications turn into links (parseLinkedText):
    const link = /\[([^\]]+)\]\(((?:https?:\/\/|command:|file:)[^)\s]+)(?: (["'])(.+?)(\3))?\)/gi;
    assert.equal(link.test(text), false);
    assert.equal(link.test(notificationText(row({ summary: evil }))), false);
  });

  it('is one line, cut with an ellipsis', () => {
    assert.equal(plainText('a\n\n  b\tc'), 'a b c');
    const long = plainText('x'.repeat(300), 160);
    assert.equal([...long].length, 160);
    assert.ok(long.endsWith('…'));
  });

  it('shows $(name) as written in a quick pick', () => {
    assert.equal(noIcons('Run $(rm -rf) now'), 'Run $\u200b(rm -rf) now');
  });
});

describe('answers', () => {
  it('lets a question take text, and an approval only Approve or Reject', () => {
    assert.deepEqual(actionsFor('question', true), ['reply', 'open']);
    assert.deepEqual(actionsFor('approval', true), ['approve', 'reject', 'open']);
    assert.deepEqual(actionsFor('pipeline-change', true), ['approve', 'reject', 'open']);
    assert.deepEqual(actionsFor('other', true), ['open']);
  });

  it('offers only Open to a token that may not answer', () => {
    for (const kind of ['question', 'approval', 'pipeline-change', 'other'] as const)
      assert.deepEqual(actionsFor(kind, false), ['open']);
    assert.equal(scopeCanAnswer('viewer'), false);
    assert.equal(scopeCanAnswer('operator'), true);
    assert.equal(scopeCanAnswer('admin'), true);
    assert.equal(scopeCanAnswer(undefined), true, 'an older daemon without whoami: let it try');
  });
});

describe('status bar', () => {
  it('says how many work when nobody waits', () => {
    const v = statusBarView(
      { running: 3, waiting: 0, needsYou: [], projectName: 'demo' },
      SAMPLE_NOW,
    );
    assert.equal(v.text, '$(hubot) 3 working');
    assert.equal(v.attention, false);
    assert.match(v.tooltip, /^Itervox · demo: 3 working, nobody waits on you/);
  });

  it('puts who waits first, as a warning, with each request in the tooltip', () => {
    const rows = [
      row(),
      row({
        identifier: 'DEMO-7',
        kind: 'approval',
        summary: 'Run [it](command:x)?',
        waitingSince: ago(2 * 3600_000 + 14 * 60_000),
      }),
    ];
    const one = statusBarView({ running: 2, waiting: 1, needsYou: rows.slice(0, 1) }, SAMPLE_NOW);
    assert.equal(one.text, '$(bell-dot) 1 needs you · 2 working');
    assert.equal(one.attention, true);
    const two = statusBarView({ running: 2, waiting: 7, needsYou: rows }, SAMPLE_NOW);
    assert.equal(two.text, '$(bell-dot) 7 need you · 2 working');
    assert.deepEqual(two.tooltip.split('\n'), [
      'Itervox: waiting on you',
      'DEMO-4 · Question · 1m · Which of the two formats should stay?',
      'DEMO-7 · Approval · 2h 14m · Run [it] (command:x)?',
      'and 5 more',
      'Click to answer.',
    ]);
  });

  it('counts what a daemon does not list', () => {
    const v = statusBarView({ running: 1, waiting: 2, needsYou: [] }, SAMPLE_NOW);
    assert.equal(v.text, '$(bell-dot) 2 need you · 1 working');
    assert.deepEqual(v.tooltip.split('\n'), [
      'Itervox: waiting on you',
      '2 waiting; this daemon does not list them',
      'Click to answer.',
    ]);
  });

  it('says how long a request has waited', () => {
    const w = (ms: number) => waitedFor(row({ waitingSince: ago(ms) }), SAMPLE_NOW);
    assert.equal(w(45_000), '45s');
    assert.equal(w(12 * 60_000), '12m');
    assert.equal(w(3 * 3600_000), '3h');
    assert.equal(w(26 * 3600_000), '1d 2h');
    assert.equal(waitedFor(row({ waitingSince: undefined }), SAMPLE_NOW), undefined);
    assert.equal(waitedFor(row({ waitingSince: 'yesterday' }), SAMPLE_NOW), undefined);
  });
});

describe('a drafted answer (suggest_input)', () => {
  const draft = {
    text: 'Keep the ISO format, as on DEMO-2.\nThe other one is only for display.',
    sources: ['issue:DEMO-2', 'https://example.com/adr/7'],
    draftedBy: 'manager',
  };

  it('is read on questions only, within the daemon bounds', () => {
    const rows = readNeedsYou([
      { kind: 'question', identifier: 'DEMO-4', summary: 'Which format?', suggestion: draft },
      { kind: 'approval', identifier: 'DEMO-7', summary: 'Deploy?', suggestion: draft },
      {
        kind: 'question',
        identifier: 'DEMO-8',
        summary: 'Too long?',
        suggestion: { text: 'x'.repeat(3001) },
      },
      {
        kind: 'question',
        identifier: 'DEMO-9',
        summary: 'Odd sources?',
        suggestion: {
          text: 'Yes.',
          sources: ['DEMO-1', 7, '', 'y'.repeat(301), ...Array(10).fill('DEMO-2')],
        },
      },
    ]);
    assert.deepEqual(rows[0]?.suggestion, draft);
    assert.equal(rows[1]?.suggestion, undefined, 'an approval never takes a draft');
    assert.equal(rows[2]?.suggestion, undefined, 'a draft past the bounds is dropped');
    assert.deepEqual(rows[3]?.suggestion?.sources, ['DEMO-1', ...Array(7).fill('DEMO-2')]);
  });

  it('adds Send draft for a question, never for an approval or a viewer', () => {
    assert.deepEqual(actionsFor('question', true, true), ['send-draft', 'reply', 'open']);
    assert.deepEqual(actionsFor('question', true, false), ['reply', 'open']);
    assert.deepEqual(actionsFor('approval', true, true), ['approve', 'reject', 'open']);
    assert.deepEqual(actionsFor('question', false, true), ['open']);
  });

  it('says a draft is ready, and keeps the request the same when it arrives', () => {
    const plain = row();
    const drafted = row({ suggestion: draft });
    assert.match(notificationText(drafted), /A drafted answer is ready\.$/);
    assert.equal(requestKey(drafted), requestKey(plain), 'a draft arriving is not a new request');
  });

  it('shows the whole draft as plain text before it goes', () => {
    const text = draftDetail(
      row({ suggestion: { ...draft, text: 'See [the ADR](command:workbench.action.quit).' } }),
    );
    assert.match(text, /See \[the ADR\] \(command:/, 'no link the editor would run');
    assert.match(text, /Drafted by manager, from: issue:DEMO-2, https:\/\/example\.com\/adr\/7$/);
    assert.equal(draftDetail(row()), '');
  });
});

// Related work (docs/design/manager.md §3) — the issue detail's Related
// section: the items a run of the issue gets, titles and links only, each
// with why it was picked; hidden when the feature is off, before the index is
// built, or when nothing is related.
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { fireEvent, screen, waitFor, within } from '@testing-library/react';
import { authedFetch } from '../../../auth/authedFetch';
import { render } from '../../../test/render';
import { useItervoxStore } from '../../../store/itervoxStore';
import { IssueRelatedWork } from '../IssueRelatedWork';
import { routeFetch } from '../changes/__tests__/fetchMock';

vi.mock('../../../auth/authedFetch', () => ({ authedFetch: vi.fn() }));
const mockFetch = vi.mocked(authedFetch);

const RELATED_URL = '/api/v1/issues/ENG-1/related';

const related = {
  identifier: 'ENG-1',
  enabled: true,
  ready: true,
  items: [
    {
      identifier: 'ENG-2',
      title: 'Add CSV parser',
      state: 'Done',
      url: 'https://linear.app/x/ENG-2',
      prUrl: 'https://github.com/o/r/pull/87',
      prState: 'merged',
      kind: 'declared',
      reason: 'blocks this',
    },
    {
      identifier: 'ENG-3',
      title: 'Paginate the orders list',
      state: 'In Progress',
      live: true,
      kind: 'files',
      reason: 'also edits src/export.ts',
    },
    {
      identifier: 'ENG-4',
      title: 'Refunds export',
      state: 'Todo',
      url: 'https://linear.app/x/ENG-4',
      kind: 'some-future-kind',
      reason: 'shares: export, csv',
    },
  ],
};

beforeEach(() => {
  mockFetch.mockReset();
});

describe('IssueRelatedWork', () => {
  it('lists each related issue with its state, link and why it was picked', async () => {
    routeFetch(mockFetch, { [RELATED_URL]: { body: related } });
    render(<IssueRelatedWork identifier="ENG-1" />);
    const section = await screen.findByTestId('issue-related');
    expect(within(section).getByRole('heading', { name: 'Related' })).toBeInTheDocument();
    const rows = within(section).getAllByRole('listitem');
    expect(rows).toHaveLength(3);

    expect(rows[0]).toHaveTextContent('ENG-2');
    expect(rows[0]).toHaveTextContent('Add CSV parser');
    expect(rows[0]).toHaveTextContent('Done');
    expect(rows[0]).toHaveTextContent('Linked: blocks this');
    expect(within(rows[0]).getByRole('link', { name: /PR merged/ })).toHaveAttribute(
      'href',
      'https://github.com/o/r/pull/87',
    );

    expect(rows[1]).toHaveTextContent('agent running');
    expect(rows[1]).toHaveTextContent('Same files: also edits src/export.ts');
    expect(within(rows[1]).queryByRole('link')).not.toBeInTheDocument();

    // An unknown kind falls back to the weakest label.
    expect(rows[2]).toHaveTextContent('Similar: shares: export, csv');
    expect(within(rows[2]).getByRole('link', { name: /Open in tracker/ })).toHaveAttribute(
      'href',
      'https://linear.app/x/ENG-4',
    );
    expect(mockFetch).toHaveBeenCalledWith(RELATED_URL, expect.anything());
  });

  it('opens a related issue in the detail panel', async () => {
    routeFetch(mockFetch, { [RELATED_URL]: { body: related } });
    render(<IssueRelatedWork identifier="ENG-1" />);
    const section = await screen.findByTestId('issue-related');
    fireEvent.click(within(section).getByRole('button', { name: 'ENG-3' }));
    expect(useItervoxStore.getState().selectedIdentifier).toBe('ENG-3');
  });

  it.each([
    ['nothing is related', { ...related, items: [] }],
    ['the feature is off', { identifier: 'ENG-1', enabled: false, ready: false, items: [] }],
    [
      'the index is not built yet',
      { identifier: 'ENG-1', enabled: true, ready: false, items: null },
    ],
  ])('renders nothing when %s', async (_why, body) => {
    routeFetch(mockFetch, { [RELATED_URL]: { body } });
    render(<IssueRelatedWork identifier="ENG-1" />);
    await waitFor(() => {
      expect(mockFetch).toHaveBeenCalledWith(RELATED_URL, expect.anything());
    });
    expect(screen.queryByTestId('issue-related')).not.toBeInTheDocument();
  });

  it('says the list may be incomplete when the tracker did not answer', async () => {
    const linked = { ...related.items[0], identifier: 'ENG-9', reason: 'blocked by this' };
    routeFetch(mockFetch, {
      [RELATED_URL]: { body: { ...related, unavailable: true, items: [linked] } },
    });
    render(<IssueRelatedWork identifier="ENG-1" />);
    const section = await screen.findByTestId('issue-related');
    expect(within(section).getByTestId('issue-related-unavailable')).toHaveTextContent(
      "Couldn't read this issue from the tracker, so only its linked issues are shown.",
    );
    const rows = within(section).getAllByRole('listitem');
    expect(rows).toHaveLength(1);
    expect(rows[0]).toHaveTextContent('Linked: blocked by this');
  });

  it('says so even when no linked issue is known', async () => {
    routeFetch(mockFetch, {
      [RELATED_URL]: { body: { ...related, unavailable: true, items: [] } },
    });
    render(<IssueRelatedWork identifier="ENG-1" />);
    const section = await screen.findByTestId('issue-related');
    expect(within(section).getByTestId('issue-related-unavailable')).toHaveTextContent(
      "Couldn't read this issue from the tracker, and no linked issues are known.",
    );
    expect(within(section).queryAllByRole('listitem')).toHaveLength(0);
  });

  it('renders nothing when the request fails', async () => {
    routeFetch(mockFetch, {
      [RELATED_URL]: { status: 503, body: { error: { code: 'not_supported' } } },
    });
    render(<IssueRelatedWork identifier="ENG-1" />);
    await waitFor(() => {
      expect(mockFetch).toHaveBeenCalledWith(RELATED_URL, expect.anything());
    });
    expect(screen.queryByTestId('issue-related')).not.toBeInTheDocument();
  });
});

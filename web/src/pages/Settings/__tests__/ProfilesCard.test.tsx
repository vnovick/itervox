import { render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it, vi } from 'vitest';
import { ProfilesCard } from '../ProfilesCard';
import { findEditor, replaceEditorText } from '../../../test/codemirror';

// ProfileRow now consumes useSkillsInventory() to surface the per-profile
// token-cost line. Stub it to avoid wrapping these tests with a QueryClient.
vi.mock('../../../queries/skills', () => ({
  useSkillsInventory: () => ({ data: null }),
}));

describe('ProfilesCard', () => {
  it('renders saved profiles as cards with active and inactive actions', () => {
    render(
      <ProfilesCard
        profileDefs={{
          planner: {
            command: 'claude --model claude-sonnet-4-6',
            backend: 'claude',
            prompt: 'Plan work.',
            enabled: true,
          },
          triage: {
            command: 'codex --model gpt-5.3-codex',
            backend: 'codex',
            prompt: 'Triage work.',
            enabled: false,
          },
        }}
        onUpsert={vi.fn().mockResolvedValue(true)}
        onDelete={vi.fn().mockResolvedValue(true)}
      />,
    );

    expect(screen.getByText('Active')).toBeInTheDocument();
    expect(screen.getByText('Inactive')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Deactivate' })).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Activate' })).toBeInTheDocument();
  });

  it('blocks renaming a profile to an existing profile name before save', async () => {
    const user = userEvent.setup();
    const onUpsert = vi.fn().mockResolvedValue(true);
    render(
      <ProfilesCard
        profileDefs={{
          qa: {
            command: 'claude --model claude-sonnet-4-6',
            backend: 'claude',
            prompt: 'QA work.',
            enabled: true,
          },
          pm: {
            command: 'codex --model gpt-5.3-codex',
            backend: 'codex',
            prompt: 'PM work.',
            enabled: true,
          },
        }}
        onUpsert={onUpsert}
        onDelete={vi.fn().mockResolvedValue(true)}
      />,
    );

    const qaCard = screen.getByText('qa').closest('article');
    expect(qaCard).not.toBeNull();
    await user.click(within(qaCard as HTMLElement).getByRole('button', { name: 'Edit' }));

    const nameInput = screen.getByLabelText('Profile Name');
    await user.clear(nameInput);
    await user.type(nameInput, 'pm');
    await user.click(screen.getByRole('button', { name: 'Save Changes' }));

    expect(onUpsert).not.toHaveBeenCalled();
    expect(screen.getByText('Profile names must be unique.')).toBeInTheDocument();
  });

  it('submits edited schema-2 profile file content and paths', async () => {
    const user = userEvent.setup();
    const onUpsert = vi.fn().mockResolvedValue(true);
    render(
      <ProfilesCard
        profileDefs={{
          qa: {
            command: 'claude',
            backend: 'claude',
            prompt: '# QA INSTRUCTIONS',
            soul: '# QA SOUL',
            instructions: '# QA INSTRUCTIONS',
            soulFile: '.itervox/agents/qa/SOUL.md',
            instructionsFile: '.itervox/agents/qa/INSTRUCTIONS.md',
            enabled: true,
          },
        }}
        onUpsert={onUpsert}
        onDelete={vi.fn().mockResolvedValue(true)}
      />,
    );

    const qaCard = screen.getByText('qa').closest('article');
    expect(qaCard).not.toBeNull();
    await user.click(within(qaCard as HTMLElement).getByRole('button', { name: 'Edit' }));

    // The prompt files are CodeMirror editors (#122), loaded lazily.
    const soul = await findEditor('SOUL.md');
    const instructions = await findEditor('INSTRUCTIONS.md');
    expect(soul.state.doc.toString()).toBe('# QA SOUL');
    expect(instructions.state.doc.toString()).toBe('# QA INSTRUCTIONS');
    replaceEditorText(soul, '# Updated SOUL');
    replaceEditorText(instructions, '# Updated INSTRUCTIONS');
    await user.click(screen.getByRole('button', { name: 'Save Changes' }));

    await waitFor(() => {
      expect(onUpsert).toHaveBeenCalledTimes(1);
    });
    const call = onUpsert.mock.calls[0];
    expect(call.slice(0, 8)).toEqual([
      'qa',
      'claude',
      'claude',
      '# Updated INSTRUCTIONS',
      '# Updated SOUL',
      '# Updated INSTRUCTIONS',
      '.itervox/agents/qa/SOUL.md',
      '.itervox/agents/qa/INSTRUCTIONS.md',
    ]);
    expect(call[8]).toBe(true);
    expect(call[9]).toEqual([]);
    expect(call[10]).toBeUndefined();
    expect(call[11]).toBe('qa');
  });

  it('focusProfileName (the command palette) opens that profile editor; rows carry an anchor', async () => {
    render(
      <ProfilesCard
        profileDefs={{ qa: { command: 'claude', backend: 'claude', enabled: true } }}
        onUpsert={vi.fn().mockResolvedValue(true)}
        onDelete={vi.fn().mockResolvedValue(true)}
        focusProfileName="qa"
      />,
    );
    expect(await screen.findByRole('dialog', { name: /Edit "qa"/ })).toBeInTheDocument();
    expect(document.getElementById('profile-qa')).not.toBeNull();
  });

  it('shows each profile track record, "no runs" for an idle one, and nothing without records', () => {
    const defs = {
      planner: { command: 'claude', backend: 'claude', prompt: 'Plan.', enabled: true },
      triage: { command: 'codex', backend: 'codex', prompt: 'Triage.', enabled: true },
    };
    const { rerender } = render(
      <ProfilesCard
        profileDefs={defs}
        onUpsert={vi.fn().mockResolvedValue(true)}
        onDelete={vi.fn().mockResolvedValue(true)}
        records={{
          planner: [
            { label: 'Runs', value: '6' },
            { label: 'Succeeded', value: '100%' },
          ],
          triage: [],
        }}
        recordWindow="7 days"
      />,
    );
    const planner = screen.getByTestId('profile-record-planner');
    expect(within(planner).getByText('Last 7 days:')).toBeInTheDocument();
    expect(within(planner).getByText('Runs').nextSibling).toHaveTextContent('6');
    expect(within(planner).getByText('100%')).toBeInTheDocument();
    expect(
      within(screen.getByTestId('profile-record-triage')).getByText('no runs'),
    ).toBeInTheDocument();
    rerender(
      <ProfilesCard
        profileDefs={defs}
        onUpsert={vi.fn().mockResolvedValue(true)}
        onDelete={vi.fn().mockResolvedValue(true)}
      />,
    );
    expect(screen.queryByTestId('profile-record-planner')).toBeNull();
  });
});

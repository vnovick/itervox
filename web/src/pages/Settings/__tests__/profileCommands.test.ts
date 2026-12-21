import { describe, expect, it } from 'vitest';

import { AllowedAgentActionSchema } from '../../../types/schemas';
import {
  AGENT_ACTION_OPTIONS,
  applyBackendSelection,
  applyModelSelection,
  commandToBackend,
  draftFromProfileDef,
  isSimpleBackendCommand,
  modelsForBackend,
  normalizeAllowedActions,
  normalizeBackend,
  normalizeCommandForSave,
} from '../profileCommands';

describe('profileCommands', () => {
  it('infers codex from absolute paths and env-prefixed commands', () => {
    expect(commandToBackend('/opt/tools/codex --model gpt-5.3-codex')).toBe('codex');
    expect(commandToBackend('OPENAI_API_KEY=x env /opt/tools/codex --model gpt-5.2-codex')).toBe(
      'codex',
    );
  });

  it('preserves custom wrapper commands when switching backend', () => {
    expect(applyBackendSelection('run-codex-wrapper --json', 'claude', 'codex')).toEqual({
      command: 'run-codex-wrapper --json',
      model: '',
    });
  });

  it('rewrites simple commands when switching backend', () => {
    expect(applyBackendSelection('claude --model claude-sonnet-4-6', 'claude', 'codex')).toEqual({
      command: 'codex',
      model: '',
    });
  });

  it('updates the model flag without flattening custom commands', () => {
    expect(
      applyModelSelection(
        'run-codex-wrapper --danger --model gpt-5.2-codex --json',
        'codex',
        'gpt-5.3-codex',
      ),
    ).toBe('run-codex-wrapper --danger --model gpt-5.3-codex --json');
  });

  it('maps OpenCode, Cursor and custom commands and selections', () => {
    expect(commandToBackend('opencode --model anthropic/claude-sonnet-4-5')).toBe('opencode');
    expect(commandToBackend('omp --model anthropic/claude-sonnet-4-5')).toBe('omp');
    expect(commandToBackend('/usr/local/bin/cursor-agent')).toBe('cursor');
    expect(commandToBackend('./wrapper.sh', 'custom')).toBe('custom');
    expect(normalizeBackend('cursor')).toBe('cursor');
    expect(normalizeBackend('gemini')).toBe('claude');
    expect(applyBackendSelection('claude', 'claude', 'cursor')).toEqual({
      command: 'cursor-agent',
      model: '',
    });
    expect(applyModelSelection('opencode', 'opencode', 'openai/gpt-5')).toBe(
      'opencode --model openai/gpt-5',
    );
    // Custom has no CLI of its own: the command is the operator's.
    expect(applyBackendSelection('codex', 'codex', 'custom')).toEqual({ command: '', model: '' });
    expect(normalizeCommandForSave('', 'custom')).toBe('');
    expect(isSimpleBackendCommand('cursor-agent --model gpt-5', 'cursor')).toBe(true);
    expect(modelsForBackend('opencode')).toEqual([]);
    expect(modelsForBackend('opencode', { opencode: [{ id: 'a/b', label: 'a/b' }] })).toEqual([
      { id: 'a/b', label: 'a/b' },
    ]);
  });

  it('normalizes blank commands back to the backend default', () => {
    expect(normalizeCommandForSave('   ', 'codex')).toBe('codex');
  });

  it('keeps wrapper commands and prompts intact when hydrating a profile', () => {
    expect(isSimpleBackendCommand('/usr/local/bin/codex --model gpt-5.3-codex', 'codex')).toBe(
      true,
    );
    expect(
      draftFromProfileDef({
        command: 'run-codex-wrapper --json',
        backend: 'codex',
        prompt: 'Investigate failures.',
        allowedActions: ['comment', 'provide_input'],
      }),
    ).toMatchObject({
      backend: 'codex',
      command: 'run-codex-wrapper --json',
      prompt: 'Investigate failures.',
      allowedActions: ['comment', 'provide_input'],
    });
  });

  it('hydrates file-backed profile text from soul and instructions', () => {
    expect(
      draftFromProfileDef({
        command: 'claude',
        soul: '# QA SOUL',
        instructions: '# QA INSTRUCTIONS',
        prompt: 'legacy fallback',
        soulFile: '.itervox/agents/qa/SOUL.md',
        instructionsFile: '.itervox/agents/qa/INSTRUCTIONS.md',
      }),
    ).toMatchObject({
      soul: '# QA SOUL',
      instructions: '# QA INSTRUCTIONS',
      prompt: '# QA INSTRUCTIONS',
      soulFile: '.itervox/agents/qa/SOUL.md',
      instructionsFile: '.itervox/agents/qa/INSTRUCTIONS.md',
    });
  });
});

describe('FE-3: agent-action options track the canonical schema', () => {
  it('AGENT_ACTION_OPTIONS covers every canonical action (incl. merge_pr)', () => {
    const canonical = AllowedAgentActionSchema.options as readonly string[];
    const optionIds = AGENT_ACTION_OPTIONS.map((o) => o.id);
    for (const action of canonical) expect(optionIds).toContain(action);
  });

  it('normalizeAllowedActions preserves merge_pr on save', () => {
    const result = normalizeAllowedActions(['comment', 'merge_pr'], ['comment', 'merge_pr']);
    expect(result).toContain('merge_pr');
  });

  it('offers the read-only research action and keeps it on save', () => {
    expect(AllowedAgentActionSchema.options).toContain('research');
    const option = AGENT_ACTION_OPTIONS.find((o) => o.id === 'research');
    expect(option?.label).toBe('Research related work');
    expect(option?.description).toContain('read-only');
    expect(option?.description).toContain('untrusted data');
    expect(normalizeAllowedActions(['research', 'comment'], ['comment', 'research'])).toEqual([
      'comment',
      'research',
    ]);
    // A daemon that does not support it yet: not offered, not saved.
    expect(normalizeAllowedActions(['research'], ['comment'])).toEqual([]);
  });
});

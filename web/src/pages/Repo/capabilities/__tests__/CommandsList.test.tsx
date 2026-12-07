import { render, screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';
import type { SkillsInventory } from '../../../../types/schemas';
import { CommandsList } from '../CommandsList';
import { inventoryTotals } from '../skillsFormat';

const INVENTORY: SkillsInventory = {
  ScanTime: '2026-12-05T00:00:00Z',
  Commands: [
    {
      Name: 'sitrep',
      Description: 'Situation report',
      Provider: 'omp',
      Source: 'project-omp',
      FilePath: '/repo/.omp/commands/sitrep.md',
      ApproxTokens: 1200,
    },
    { Name: 'mine', Provider: 'omp', Source: 'user-omp', ApproxTokens: 10 },
  ],
  Prompts: [
    { Name: 'review', Provider: 'codex', Source: 'user-codex', ApproxTokens: 30 },
    { Name: 'triage', Provider: 'omp', Source: 'project-omp', ApproxTokens: 5 },
  ],
  Plugins: [
    {
      Name: 'tools',
      Provider: 'claude',
      Source: 'user',
      ApproxTokens: 0,
      Commands: [{ Name: 'deploy', Description: 'Ship it' }],
    },
  ],
};

describe('CommandsList', () => {
  it('lists commands for every provider that has them', () => {
    render(<CommandsList inventory={INVENTORY} />);
    expect(screen.getByText('/sitrep')).toBeInTheDocument();
    expect(screen.getByText('omp (project) · Situation report · 1.2k tok')).toBeInTheDocument();
    expect(screen.getByText('/mine')).toBeInTheDocument();
    expect(screen.getByText('omp (user) · 10 tok')).toBeInTheDocument();
    expect(screen.getByText('/prompts:review')).toBeInTheDocument();
    expect(screen.getByText('Codex (user) · 30 tok')).toBeInTheDocument();
    expect(screen.getByText('/prompts:triage')).toBeInTheDocument();
    expect(screen.getByText('/deploy')).toBeInTheDocument();
    expect(screen.getByText('Plugin (tools) · Ship it')).toBeInTheDocument();
    expect(screen.getByText('/sitrep')).toHaveAttribute('title', '/repo/.omp/commands/sitrep.md');
  });

  it('explains where commands come from when there are none', () => {
    render(<CommandsList inventory={{ ScanTime: '2026-12-05T00:00:00Z' }} />);
    expect(screen.getByText(/No commands found in \.omp\/commands/)).toBeInTheDocument();
  });

  it('counts commands on the tile and keeps them and extensions out of the context budget', () => {
    const { counts, tokens } = inventoryTotals({
      ...INVENTORY,
      Extensions: [
        { Name: 'guard', Provider: 'omp', Source: 'project-omp', Scope: 'project', FilePath: '/x' },
      ],
      Tools: [{ Name: 't', Provider: 'omp', Source: 'user-omp', FilePath: '/y' }],
    });
    expect(counts.commands).toBe(5);
    expect(tokens.commands).toBe(1245);
    expect(counts.extensions).toBe(2);
    expect(tokens.extensions).toBe(0);
  });
});

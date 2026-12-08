import { render, screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';
import { ExtensionsList } from '../ExtensionsList';

describe('ExtensionsList', () => {
  it('lists extensions and tools, marking project extensions that load without a trust step', () => {
    render(
      <ExtensionsList
        extensions={[
          {
            Name: 'guard',
            Provider: 'omp',
            Source: 'project-omp',
            Scope: 'project',
            FilePath: '/repo/.omp/extensions/guard.ts',
            NoTrustStep: true,
          },
          {
            Name: 'mine',
            Provider: 'omp',
            Source: 'user-omp',
            Scope: 'user',
            FilePath: '/home/u/.omp/agent/extensions/mine.ts',
          },
        ]}
        tools={[
          {
            Name: 'deploy',
            Provider: 'omp',
            Source: 'project-omp',
            FilePath: '/repo/.omp/tools/deploy.ts',
          },
        ]}
      />,
    );
    expect(screen.getByText('guard')).toBeInTheDocument();
    expect(screen.getByText('extension · omp (project)')).toBeInTheDocument();
    expect(screen.getByText('mine')).toBeInTheDocument();
    expect(screen.getByText('extension · omp (user)')).toBeInTheDocument();
    expect(screen.getAllByText('loads without a trust step')).toHaveLength(1);
    expect(screen.getByText('deploy')).toBeInTheDocument();
    expect(screen.getByText('tool · omp (project)')).toBeInTheDocument();
  });

  it('says where it looked when there is nothing', () => {
    render(<ExtensionsList extensions={null} />);
    expect(screen.getByText(/No omp extensions or custom tools/)).toBeInTheDocument();
  });
});

// ExtensionsList — the expanded "Extensions" section of SkillsCard: omp
// extension modules and custom tools, the code omp loads into its process.
// Listed by name and path only. A project-level extension is marked: omp
// loads it without asking whether the directory is trusted.

import type { CustomTool, OmpExtension } from '../../../types/schemas';
import { labelSource } from './skillsFormat';

const EMPTY_EXTENSIONS: readonly OmpExtension[] = [];
const EMPTY_TOOLS: readonly CustomTool[] = [];

export function ExtensionsList({
  extensions,
  tools,
}: {
  extensions?: readonly OmpExtension[] | null;
  tools?: readonly CustomTool[] | null;
}) {
  const exts = extensions ?? EMPTY_EXTENSIONS;
  const toolItems = tools ?? EMPTY_TOOLS;
  return (
    <ul className="border-theme-line mt-3 space-y-1 border-t pt-3" aria-label="Extensions">
      {exts.map((e) => (
        <li
          key={`ext-${e.FilePath}`}
          className="flex items-center justify-between gap-2 text-xs"
          title={e.FilePath}
        >
          <span className="text-theme-text font-mono">{e.Name}</span>
          <span className="text-theme-muted flex min-w-0 items-center gap-1.5">
            <span className="truncate">extension · {labelSource(e.Source)}</span>
            {e.NoTrustStep && <span className="pill-warn">loads without a trust step</span>}
          </span>
        </li>
      ))}
      {toolItems.map((t) => (
        <li
          key={`tool-${t.FilePath}`}
          className="flex items-center justify-between gap-2 text-xs"
          title={t.FilePath}
        >
          <span className="text-theme-text font-mono">{t.Name}</span>
          <span className="text-theme-muted truncate">tool · {labelSource(t.Source)}</span>
        </li>
      ))}
      {exts.length === 0 && toolItems.length === 0 && (
        <li className="text-theme-muted text-xs">
          No omp extensions or custom tools found in .omp/ or the omp agent directory.
        </li>
      )}
    </ul>
  );
}

import { useItervoxStore } from '../store/itervoxStore';
import type { InputSuggestion } from '../types/schemas';

/**
 * The drafted answer (suggest_input) on an issue's waiting question, from
 * the snapshot's input-required entries; undefined when there is none.
 */
export function useInputSuggestion(identifier: string): InputSuggestion | undefined {
  return useItervoxStore(
    (s) =>
      s.snapshot?.inputRequired?.find(
        (entry) => entry.identifier === identifier && entry.state === 'input_required',
      )?.suggestion,
  );
}

import { openCompanionWindow } from '../../../utils/companionWindow';
import { plainButtonClass } from '../../ui/button/buttonRecipe';

const BUTTON = plainButtonClass('secondary', 'xs', { pill: true });

/** Opens the issue's plan & review companion in its own window. */
export function OpenCompanionButton({ identifier }: { identifier: string }) {
  return (
    <button
      type="button"
      className={BUTTON}
      title="Open the plan & review companion in its own window"
      onClick={() => {
        openCompanionWindow(identifier);
      }}
    >
      Open companion ↗
    </button>
  );
}

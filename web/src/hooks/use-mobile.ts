// SPDX-License-Identifier: AGPL-3.0-or-later
import * as React from "react";

const MOBILE_BREAKPOINT = 768;
// At 768–1279px an expanded sidebar squeezes tables and cards; callers collapse
// the sidebar to icons below this width.
export const TABLET_BREAKPOINT = 1280;

function useBelow(breakpoint: number) {
  const [below, setBelow] = React.useState<boolean | undefined>(undefined);

  React.useEffect(() => {
    const media = window.matchMedia(`(max-width: ${breakpoint - 1}px)`);
    const update = () => setBelow(window.innerWidth < breakpoint);
    media.addEventListener("change", update);
    update();
    return () => media.removeEventListener("change", update);
  }, [breakpoint]);

  // undefined until measured, so callers can distinguish "unknown" from false.
  return below;
}

export function useIsMobile() {
  return !!useBelow(MOBILE_BREAKPOINT);
}

export function useIsTablet() {
  return useBelow(TABLET_BREAKPOINT);
}

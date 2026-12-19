#!/usr/bin/env python3
"""winbounds.py [OWNER]: print the on-screen windows of OWNER (default
itervox-desktop) as `title  W:H:X:Y` (an ffmpeg crop on a 1x display),
front to back. Uses Quartz; needs no Accessibility permission."""
import sys
import Quartz
owner = sys.argv[1] if len(sys.argv) > 1 else "itervox-desktop"
opts = Quartz.kCGWindowListOptionOnScreenOnly | Quartz.kCGWindowListExcludeDesktopElements
for w in Quartz.CGWindowListCopyWindowInfo(opts, Quartz.kCGNullWindowID):
    if owner.lower() not in str(w.get("kCGWindowOwnerName", "")).lower():
        continue
    b = w["kCGWindowBounds"]
    print(f'{w.get("kCGWindowName", "")!s:40} layer={w["kCGWindowLayer"]} '
          f'{int(b["Width"])}:{int(b["Height"])}:{int(b["X"])}:{int(b["Y"])}')

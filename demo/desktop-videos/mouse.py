#!/usr/bin/env python3
"""mouse.py move X Y | click X Y [right] | scroll DY: visible pointer moves
and clicks at screen coordinates (Quartz), for the parts of the app that the
accessibility tree does not expose (the project tab strip)."""
import sys, time
import Quartz as Q

def pos():
    return Q.CGEventGetLocation(Q.CGEventCreate(None))

def move(x, y, dur=0.5):
    p = pos(); n = max(1, int(dur * 60))
    for i in range(1, n + 1):
        t = i / n; t = t * t * (3 - 2 * t)
        Q.CGEventPost(Q.kCGHIDEventTap, Q.CGEventCreateMouseEvent(None, Q.kCGEventMouseMoved,
                      (p.x + (x - p.x) * t, p.y + (y - p.y) * t), 0))
        time.sleep(dur / n)

def click(x, y, right=False):
    move(x, y)
    down, up, btn = ((Q.kCGEventRightMouseDown, Q.kCGEventRightMouseUp, Q.kCGMouseButtonRight) if right
                     else (Q.kCGEventLeftMouseDown, Q.kCGEventLeftMouseUp, Q.kCGMouseButtonLeft))
    time.sleep(0.15)
    Q.CGEventPost(Q.kCGHIDEventTap, Q.CGEventCreateMouseEvent(None, down, (x, y), btn)); time.sleep(0.08)
    Q.CGEventPost(Q.kCGHIDEventTap, Q.CGEventCreateMouseEvent(None, up, (x, y), btn))

cmd = sys.argv[1]
if cmd == "move": move(float(sys.argv[2]), float(sys.argv[3]))
elif cmd == "click": click(float(sys.argv[2]), float(sys.argv[3]), len(sys.argv) > 4)
elif cmd == "scroll":
    dy = int(sys.argv[2]); step = 1 if dy > 0 else -1
    for _ in range(abs(dy)):
        Q.CGEventPost(Q.kCGHIDEventTap, Q.CGEventCreateScrollWheelEvent(None, Q.kCGScrollEventUnitPixel, 1, -step * 40)); time.sleep(0.02)

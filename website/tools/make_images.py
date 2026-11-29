"""Generate Remembrances illustrations in the Digio binary language:
circles (0), straight bars (1), thin rules. Flat colours, no gradients."""
import random, math, sys, os
OUT = sys.argv[1]
BLACK, WHITE, GREEN, VIOLET, MUTED = "#191e25", "#e6e2dd", "#bcffe9", "#583cff", "#adabaa"
def svg(w, h, body, bg=None):
    b = f'<rect width="{w}" height="{h}" fill="{bg}"/>' if bg else ""
    return f'<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 {w} {h}" width="{w}" height="{h}">{b}{body}</svg>'
def ring(x, y, r, c, sw):  return f'<circle cx="{x:.1f}" cy="{y:.1f}" r="{r:.1f}" fill="none" stroke="{c}" stroke-width="{sw}"/>'
def dot(x, y, r, c):       return f'<circle cx="{x:.1f}" cy="{y:.1f}" r="{r:.1f}" fill="{c}"/>'
def bar(x, y, w, h, c):    return f'<rect x="{x:.1f}" y="{y:.1f}" width="{w:.1f}" height="{h:.1f}" fill="{c}"/>'
def line(x1, y1, x2, y2, c, sw): return f'<line x1="{x1:.1f}" y1="{y1:.1f}" x2="{x2:.1f}" y2="{y2:.1f}" stroke="{c}" stroke-width="{sw}"/>'
def write(name, s):
    open(os.path.join(OUT, name), "w").write(s)

# 1. Hero: a memory field. A grid of 0/1 cells; a recalled cluster lights up in
# green, joined by orthogonal violet links (the "recall path").
random.seed(17)
W, H, step = 1200, 900, 60
cols, rows = W // step, H // step
body = []
cells = {}
for cx in range(cols):
    for cy in range(rows):
        x, y = cx * step + step / 2, cy * step + step / 2
        d = math.hypot(x - 640, y - 450) / 520
        if random.random() < 0.18 + 0.5 * max(0, 1 - d):
            cells[(cx, cy)] = random.choice("01")
recall = [(8, 4), (11, 4), (11, 7), (14, 7), (14, 10), (9, 10), (9, 12), (6, 7)]
path = []
for (a, b), (c, d) in zip(recall, recall[1:]):
    path.append(line(a*step+30, b*step+30, c*step+30, b*step+30, VIOLET, 3))
    path.append(line(c*step+30, b*step+30, c*step+30, d*step+30, VIOLET, 3))
body += path
for (cx, cy), v in cells.items():
    if (cx, cy) in recall: continue
    x, y = cx * step + 30, cy * step + 30
    if v == "0": body.append(ring(x, y, 11, WHITE, 3))
    else:        body.append(bar(x - 1.5, y - 14, 3, 28, WHITE))
for i, (cx, cy) in enumerate(recall):
    x, y = cx * step + 30, cy * step + 30
    body.append(dot(x, y, 20, GREEN))
    body.append(ring(x, y, 9, BLACK, 3) if i % 2 == 0 else bar(x - 1.5, y - 11, 3, 22, BLACK))
write("hero-memory-field.svg", svg(W, H, "".join(body)))

# 2. Layer icons, 64 grid, stroke 3, built only from circles and straight bars.
def icon(name, parts, c=WHITE):
    write(f"layer-{name}.svg", svg(64, 64, "".join(parts).replace("#C", c)))
S = 3
icon("facts", [ring(20, 32, 10, "#C", S), bar(30, 30.5, 26, S, "#C"), bar(44, 30.5, S, 12, "#C"), bar(51, 30.5, S, 9, "#C")])
icon("vectors", [line(10, 54, 10, 10, "#C", S), line(10, 54, 56, 54, "#C", S), ring(26, 36, 4, "#C", S), ring(40, 24, 4, "#C", S), ring(46, 40, 4, "#C", S), line(10, 54, 38, 26, "#C", S)])
icon("graph", [ring(16, 16, 7, "#C", S), ring(48, 16, 7, "#C", S), ring(32, 48, 7, "#C", S), line(23, 16, 41, 16, "#C", S), line(19, 22, 28, 42, "#C", S), line(45, 22, 36, 42, "#C", S)])
icon("events", [line(8, 32, 56, 32, "#C", S), ring(16, 32, 5, "#C", S), ring(32, 32, 5, "#C", S), ring(48, 32, 5, "#C", S), bar(14.5, 12, S, 12, "#C"), bar(30.5, 40, S, 12, "#C"), bar(46.5, 12, S, 12, "#C")])
icon("kb", [line(14, 8, 14, 56, "#C", S), line(14, 8, 44, 8, "#C", S), line(44, 8, 50, 14, "#C", S), line(50, 14, 50, 56, "#C", S), line(14, 56, 50, 56, "#C", S), bar(21, 20, 22, S, "#C"), bar(21, 28, 16, S, "#C"), ring(26, 42, 5, "#C", S), ring(38, 42, 5, "#C", S), line(31, 42, 33, 42, "#C", S)])
icon("code", [line(22, 18, 10, 32, "#C", S), line(10, 32, 22, 46, "#C", S), line(42, 18, 54, 32, "#C", S), line(54, 32, 42, 46, "#C", S), bar(30.5, 14, S, 36, "#C")])

# 3. "How it works" diagram strip: agent -> MCP -> memory layers, one image.
body = []
body.append(ring(110, 150, 70, WHITE, 3)); body.append(bar(108.5, 115, 3, 70, WHITE))
body.append(line(180, 150, 420, 150, VIOLET, 3))
for i in range(5): body.append(dot(220 + i * 45, 150, 6, VIOLET))
body.append(f'<rect x="420" y="80" width="200" height="140" fill="none" stroke="{WHITE}" stroke-width="3"/>')
for i in range(4): body.append(bar(450, 110 + i * 25, 140 - i * 25, 3, WHITE))
body.append(line(620, 150, 760, 150, VIOLET, 3))
for i, yy in enumerate([40, 95, 150, 205, 260]):
    body.append(line(760, 150, 760, yy, VIOLET, 3)); body.append(line(760, yy, 820, yy, VIOLET, 3))
    body.append(dot(845, yy, 22, GREEN if i == 2 else WHITE))
    body.append(ring(845, yy, 9, BLACK, 3) if i % 2 == 0 else bar(843.5, yy - 11, 3, 22, BLACK))
    for j in range(5 - i): body.append(bar(885 + j * 40, yy - 1.5, 28, 3, MUTED))
write("how-it-works.svg", svg(1120, 300, "".join(body)))

# 4. Social card 1200x630 (no text: text is added in HTML / by Hugo).
random.seed(5)
body = []
for cx in range(20):
    for cy in range(10):
        if random.random() < 0.42 and cx > 9:
            x, y = cx * 60 + 30, cy * 63 + 32
            body.append(ring(x, y, 11, WHITE, 3) if random.random() < 0.5 else bar(x - 1.5, y - 14, 3, 28, WHITE))
for (x, y) in [(870, 220), (990, 220), (990, 410), (1110, 410)]:
    body.append(dot(x, y, 20, GREEN))
body.append(line(870, 220, 990, 220, VIOLET, 3)); body.append(line(990, 220, 990, 410, VIOLET, 3)); body.append(line(990, 410, 1110, 410, VIOLET, 3))
write("og-card-pattern.svg", svg(1200, 630, "".join(body), BLACK))
print("ok", sorted(os.listdir(OUT)))

// SPDX-License-Identifier: GPL-3.0-or-later
// Source: gm-chronicler@715edf30b9118df47958f99628a29ee92d3ecf08 tree 7b2728c5dd95c71a7721fd1b1623280cb4ed64ed path progress.go (modified by tools/import-chronicler.py)
package chronicler

// Progress reporting is disabled in the embedded private engine.
func (a *App) queueProgress(r Run, event string) {}

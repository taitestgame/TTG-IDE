---
name: ttg-ui-design
description: "Permanent UI/UX Design System and frontend craft standard for TTG IDE based on Halyard, UI/UX Pro Max, Impeccable (Operate Mode), and Vercel React/Web Guidelines. Use whenever designing, editing, auditing, or polishing any TTG IDE frontend component or stylesheet."
---

# TTG IDE UI/UX Design System Skill

## Authority Precedence
`TTG Design System` > `Halyard Reference` > `UI/UX Pro Max` > `Impeccable (Operate Mode)` > `Vercel Guidelines`

## Required Reference Files
Before modifying any file under `antigravity_app/frontend/src/`, read:
1. `docs/design-system/MASTER.md`
2. `docs/design-system/DESIGN_TOKENS.md`
3. `docs/design-system/COMPONENT_RULES.md`
4. `docs/design-system/LAYOUT_RULES.md`
5. `docs/design-system/ANTI_PATTERNS.md`

## Core Design Standards
- **Design Tokens**: Consume `--ttg-*` semantic CSS variables from `antigravity_app/frontend/src/styles/design-system.css`. Never hardcode dark-only backgrounds (`#0b1120`, `#111827`, `#090b10`) in components.
- **Themes**: Support `halyard-dark`, `halyard-light`, and `halyard-system` (`prefers-color-scheme`) seamlessly across Vibe Mode, IDE Mode (including Monaco), TTG Assistant, Research Lab, and Settings.
- **Visual Language**: Restrained desktop IDE craft — bluish-neutral layered surfaces, `1px` hairline borders, monochrome primary buttons, calm blue (`--ttg-accent`) strictly for active selection/focus/running states.
- **Prohibited**: Purple-cyan gradients, decorative `backdrop-filter: blur`, neon glow shadows, emoji replacing Lucide SVG icons, nested cards, removed focus rings, or placeholder/fake controls.
- **React & Performance (Vercel)**: Avoid waterfalls, minimize re-renders with stable callbacks/memoization where needed, keep bundle lean, never add runtime UI frameworks unnecessarily.

## Verification Workflow
Run inside `antigravity_app/frontend`:
```bash
npm run design:check
npm test
npm run build
```

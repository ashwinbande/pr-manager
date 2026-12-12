package config

// Hook/keybinding command validation (SPEC section 8.2): the known
// placeholder and environment-variable names, and the shell quote-state
// scanner that rejects placeholders anywhere inside single or double
// quotes while accepting bare tokens and $PR_MANAGER_* env vars inside quotes.

# deskconn's zsh integration for persistent terminals. zsh finds this file through ZDOTDIR,
# which the daemon points here. It puts the user's ZDOTDIR back first, so zsh reads the rest
# of the user's startup files as it would have, then sources the user's own .zshenv.
if [[ -n "${DESKCONN_ZDOTDIR+x}" ]]; then
  builtin export ZDOTDIR="$DESKCONN_ZDOTDIR"
  builtin unset DESKCONN_ZDOTDIR
else
  builtin unset ZDOTDIR
fi
[[ -r "${ZDOTDIR:-$HOME}/.zshenv" ]] && builtin source "${ZDOTDIR:-$HOME}/.zshenv"

# Sets the terminal's title: the directory at the prompt, and the command while it runs. The
# hooks go in before the user's .zshrc runs, so a title its own hooks set (oh-my-zsh's, a
# theme's) comes after and wins.
if [[ -o interactive ]]; then
  builtin autoload -Uz add-zsh-hook
  _deskconn_title_precmd() { builtin print -rn -- $'\e]2;'"${(%):-%~}"$'\a' }
  _deskconn_title_preexec() { builtin print -rn -- $'\e]2;'"${(V)1%%$'\n'*}"$'\a' }
  add-zsh-hook precmd _deskconn_title_precmd
  add-zsh-hook preexec _deskconn_title_preexec
fi

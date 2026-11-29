// app.js is the editor's own script, served from the editor itself. It uses
// no eval, no Function constructor and no string timers, so the page's content
// security policy can forbid all three.
//
// The page works with this file doing nothing: the buffer tracking, the
// unsaved-changes guards and Ctrl+S arrive with the editor panel.
"use strict";

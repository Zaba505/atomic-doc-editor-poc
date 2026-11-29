// app.js is the editor's own script, served from the editor itself. It uses
// no eval, no Function constructor and no string timers, so the page's content
// security policy can forbid all three.
//
// It owns B, the buffer state of the open file (design §5.3): "saved" or
// "unsaved". B lives only here and is never sent to the server. The page
// works without this file; it adds the unsaved-changes guards and Ctrl+S.
"use strict";

(function () {
  let buffer = "saved";

  // editorPanel is #editor, which every file request targets.
  function editorPanel() {
    return document.getElementById("editor");
  }

  // setBuffer sets B and shows the unsaved-changes indicator while it is
  // unsaved.
  function setBuffer(state) {
    buffer = state === "unsaved" ? "unsaved" : "saved";
    const panel = editorPanel();
    const indicator = panel && panel.querySelector(".unsaved");
    if (indicator) {
      indicator.hidden = buffer !== "unsaved";
    }
  }

  // isEditorTarget reports whether el is #editor.
  function isEditorTarget(el) {
    return el instanceof Element && el.id === "editor";
  }

  // Typing in the open file's textarea makes B unsaved.
  document.addEventListener("input", function (evt) {
    const el = evt.target;
    if (el instanceof HTMLTextAreaElement && el.name === "content" && el.closest("#editor")) {
      setBuffer("unsaved");
    }
  });

  // After a swap into #editor, B is what the new fragment says: saved for
  // the disk content, unsaved for a 409 or 422 that kept the user's text.
  document.addEventListener("htmx:afterSwap", function (evt) {
    if (!isEditorTarget(evt.detail.target)) {
      return;
    }
    const root = evt.detail.target.querySelector("[data-buffer]");
    setBuffer(root ? root.getAttribute("data-buffer") : "saved");
  });

  // While a save is in flight, the textarea is readonly: anything typed then
  // would be replaced by the answer's fragment, and B reset to saved, with
  // nothing asking first. A save answered elsewhere, such as a 503 into
  // #flash, leaves the textarea in place, so it is made writable again.
  function isSave(detail) {
    const elt = detail.elt;
    return elt instanceof HTMLFormElement && elt.classList.contains("editor-form") &&
      detail.requestConfig && detail.requestConfig.verb === "put";
  }

  document.addEventListener("htmx:beforeRequest", function (evt) {
    if (!isSave(evt.detail)) {
      return;
    }
    const text = evt.detail.elt.querySelector("textarea[name=content]");
    if (text && !text.readOnly) {
      text.readOnly = true;
      text.setAttribute("data-saving", "");
    }
  });

  document.addEventListener("htmx:afterRequest", function (evt) {
    if (!isSave(evt.detail)) {
      return;
    }
    const text = evt.detail.elt.querySelector("textarea[data-saving]");
    if (text && text.isConnected) {
      text.readOnly = false;
      text.removeAttribute("data-saving");
    }
  });

  // While B is unsaved, a request that would replace #editor, other than the
  // Save itself, asks first: a tree link or Reload. #file-state's refresh
  // targets itself, so it never asks.
  document.addEventListener("htmx:confirm", function (evt) {
    const detail = evt.detail;
    if (buffer !== "unsaved" || !isEditorTarget(detail.target) || detail.verb === "put") {
      return;
    }
    evt.preventDefault();
    if (window.confirm("Discard your unsaved changes to the open file?")) {
      detail.issueRequest(true);
    }
  });

  // File links replace the URL rather than push it (D17), so Back and
  // Forward leave the page: the browser asks while B is unsaved.
  window.addEventListener("beforeunload", function (evt) {
    if (buffer === "unsaved") {
      evt.preventDefault();
      evt.returnValue = "";
    }
  });

  // Ctrl+S, or Cmd+S, saves through htmx when the open file has a Save
  // button, and never opens the browser's own save dialog.
  document.addEventListener("keydown", function (evt) {
    if (!(evt.ctrlKey || evt.metaKey) || evt.altKey || evt.shiftKey || (evt.key !== "s" && evt.key !== "S")) {
      return;
    }
    evt.preventDefault();
    const panel = editorPanel();
    const form = panel && panel.querySelector("form.editor-form");
    const save = form && form.querySelector("button.save");
    if (save && !save.disabled) {
      form.requestSubmit(save);
    }
  });
})();

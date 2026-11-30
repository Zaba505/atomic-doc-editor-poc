// app.js is the editor's own script, served from the editor itself. It uses
// no eval, no Function constructor and no string timers, so the page's content
// security policy can forbid all three.
//
// It owns B, the buffer state of the open file (design §5.3): "saved" or
// "unsaved". B lives only here and is never sent to the server. The page
// works without this file; it adds the unsaved-changes guards, the open
// file's checkbox in #changes, the viewbar's Switch button and the new-view
// form's "switch to it" box, the dialog's close control, and Ctrl+S.
"use strict";

(function () {
  let buffer = "saved";

  // editorPanel is #editor, which every file request targets.
  function editorPanel() {
    return document.getElementById("editor");
  }

  // setBuffer sets B, shows the unsaved-changes indicator while it is
  // unsaved, and makes the open file's checkbox follow it.
  function setBuffer(state) {
    buffer = state === "unsaved" ? "unsaved" : "saved";
    const panel = editorPanel();
    const indicator = panel && panel.querySelector(".unsaved");
    if (indicator) {
      indicator.hidden = buffer !== "unsaved";
    }
    syncOpenBox();
    syncViewControls();
  }

  // syncViewControls makes the viewbar's Switch button and the new-view
  // form's "switch to it" box follow B (design §5.3). While B is unsaved the
  // button is disabled with the title "save or reload first", and the box is
  // unchecked and disabled, so the form sends no switch: the view is created
  // and the user is told to save first. When B is reset, both are restored,
  // the box to whether it was checked before. A form swapped in later is
  // brought in line by htmx:load. switchChoice keeps that choice across a
  // form the server re-renders while B is unsaved: the disabled box sent no
  // switch, so the re-rendered box is unchecked whatever the user chose.
  let switchChoice = null;

  function syncViewControls() {
    const unsaved = buffer === "unsaved";
    document.querySelectorAll("#viewbar button.switch").forEach(function (button) {
      if (unsaved) {
        button.disabled = true;
        button.title = "save or reload first";
      } else if (button.title === "save or reload first") {
        button.disabled = false;
        button.removeAttribute("title");
      }
    });
    document.querySelectorAll('form.view-new input[type="checkbox"][name="switch"]').forEach(function (box) {
      if (unsaved && !box.hasAttribute("data-was-checked")) {
        if (switchChoice === null) {
          switchChoice = box.checked;
        }
        box.setAttribute("data-was-checked", switchChoice ? "true" : "false");
        box.checked = false;
        box.disabled = true;
      } else if (!unsaved && box.hasAttribute("data-was-checked")) {
        box.checked = box.getAttribute("data-was-checked") === "true";
        box.removeAttribute("data-was-checked");
        box.disabled = false;
      }
    });
    if (!unsaved) {
      switchChoice = null;
    }
  }

  // openPath is the open file's path, from the editor's #open-path, or ""
  // when no file is open.
  function openPath() {
    const input = document.getElementById("open-path");
    return input instanceof HTMLInputElement ? input.value : "";
  }

  // syncOpenBox makes the open file's checkbox in #changes follow B: while
  // B is saved it is enabled and checked; while B is unsaved it is
  // unchecked, disabled and labelled "save first", so a record can't take
  // the file without the edits on screen. Any other box this disabled, for
  // a file that is no longer open, is enabled again.
  function syncOpenBox() {
    const changes = document.getElementById("changes");
    if (!changes) {
      return;
    }
    const open = openPath();
    changes.querySelectorAll('input[type="checkbox"][name="path"]').forEach(function (box) {
      const isOpen = open !== "" && box.value === open;
      const unsaved = isOpen && buffer === "unsaved";
      if (isOpen) {
        box.checked = !unsaved;
      }
      box.disabled = unsaved;
      const entry = box.closest("li");
      if (!entry) {
        return;
      }
      let note = entry.querySelector(".save-first");
      if (unsaved && !note) {
        note = document.createElement("span");
        note.className = "save-first";
        note.textContent = "save first";
        entry.appendChild(note);
      } else if (!unsaved && note) {
        note.remove();
      }
    });
  }

  // isEditorTarget reports whether el is #editor.
  function isEditorTarget(el) {
    return el instanceof Element && el.id === "editor";
  }

  // isChangesTarget reports whether el is #changes. An outerHTML swap
  // replaces it, so el may be the element that was swapped out.
  function isChangesTarget(el) {
    return el instanceof Element && el.id === "changes";
  }

  // Typing in the open file's textarea makes B unsaved.
  document.addEventListener("input", function (evt) {
    const el = evt.target;
    if (el instanceof HTMLTextAreaElement && el.name === "content" && el.closest("#editor")) {
      setBuffer("unsaved");
    }
  });

  // The panel reloads itself on changes-changed, such as after a save, and
  // the server's fresh panel holds no message and no ticked box. So a
  // reload keeps what the user had typed and ticked: kept is taken just
  // before the swap and put back just after. A record's own answer (a POST)
  // isn't a reload: its panel is the server's to fill.
  let kept = null;

  function isReload(detail) {
    return isChangesTarget(detail.target) && detail.requestConfig && detail.requestConfig.verb === "get";
  }

  document.addEventListener("htmx:beforeSwap", function (evt) {
    kept = null;
    if (!isReload(evt.detail)) {
      return;
    }
    const changes = document.getElementById("changes");
    if (!changes) {
      return;
    }
    const message = changes.querySelector('input[name="message"]');
    const ticked = [];
    changes.querySelectorAll('input[type="checkbox"][name="path"]').forEach(function (box) {
      if (box.checked) {
        ticked.push(box.value);
      }
    });
    kept = { message: message ? message.value : "", ticked: ticked };
  });

  function restoreKept() {
    const changes = document.getElementById("changes");
    if (!kept || !changes) {
      kept = null;
      return;
    }
    const message = changes.querySelector('input[name="message"]');
    if (message && message.value === "") {
      message.value = kept.message;
    }
    const ticked = kept.ticked;
    changes.querySelectorAll('input[type="checkbox"][name="path"]').forEach(function (box) {
      if (ticked.indexOf(box.value) !== -1) {
        box.checked = true;
      }
    });
    kept = null;
  }

  // After a swap into #editor, B is what the new fragment says: saved for
  // the disk content, unsaved for a 409 or 422 that kept the user's text.
  // After a swap into #changes, a reload keeps what the user had entered,
  // and the open file's box follows B again.
  document.addEventListener("htmx:afterSwap", function (evt) {
    if (isChangesTarget(evt.detail.target)) {
      restoreKept();
      syncOpenBox();
      return;
    }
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

  // Content htmx adds, such as a refreshed viewbar or the new-view form in
  // #dialog, follows B as soon as it is in the page.
  document.addEventListener("htmx:load", function () {
    syncViewControls();
  });

  // Clicking any element with data-dialog-close, such as the new-view
  // form's Close button, empties #dialog.
  document.addEventListener("click", function (evt) {
    const el = evt.target;
    if (!(el instanceof Element) || !el.closest("[data-dialog-close]")) {
      return;
    }
    const dialog = document.getElementById("dialog");
    if (dialog) {
      evt.preventDefault();
      dialog.replaceChildren();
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

  // On page load, the open file's box and the view controls follow B, which
  // a full page renders saved.
  syncOpenBox();
  syncViewControls();
})();

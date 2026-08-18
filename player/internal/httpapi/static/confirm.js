// Confirmation for the handful of controls that cannot be undone.
//
// Every destructive form carries data-confirm with the exact question to ask.
// Doing it declaratively keeps the wording next to the button in the template
// rather than buried in script.

document.addEventListener("submit", function (event) {
  var form = event.target;
  var question = form.getAttribute("data-confirm");
  if (question && !window.confirm(question)) {
    event.preventDefault();
  }
});

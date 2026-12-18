// Treat text as a UTF-8 file so older clients and the CLI can still receive it.
function bindComposer(send) {
  const field = id => document.getElementById(id);
  const zone = field('dropzone');
  const input = field('text-input');
  const error = field('text-error');
  function choose(text) {
    zone.classList.toggle('hidden', text);
    field('text-compose').classList.toggle('hidden', !text);
    field('choose-file').setAttribute('aria-pressed', String(!text));
    field('choose-text').setAttribute('aria-pressed', String(text));
  }
  field('choose-file').addEventListener('click', () => choose(false));
  field('choose-text').addEventListener('click', () => choose(true));
  if (/(?:^|[?&])type=text(?:&|$)/.test(location.search || '')) choose(true);
  field('text-send').addEventListener('click', () => {
    const bytes = new TextEncoder().encode(input.value);
    if (!bytes.length) { error.textContent = 'Enter a message first.'; return; }
    if (bytes.length > 1048576) { error.textContent = 'Text must be at most 1 MiB.'; return; }
    error.textContent = '';
    send([new File([bytes], 'airpipe-message.txt', {type:'text/plain;charset=utf-8'})]);
    input.value = '';
  });
  const pick = () => field('fileinput').click();
  zone.addEventListener('click', pick);
  zone.addEventListener('keydown', e => {
    if (e.key === 'Enter' || e.key === ' ') { e.preventDefault(); pick(); }
  });
}

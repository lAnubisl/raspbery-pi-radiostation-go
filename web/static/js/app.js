/* htmx handles requests and HTML updates. This file controls only audio and feedback. */
const player = document.getElementById('player');
const listen = document.getElementById('listen');
const playerMessage = document.getElementById('player-message');
const form = document.getElementById('upload-form');
const progressBox = document.getElementById('upload-progress');
const progress = document.getElementById('progress');
const uploadState = document.getElementById('upload-state');
const connection = document.getElementById('connection');
let connected = false;
let staleTimer;
const seekForm = document.getElementById('seek-form');
const seekRange = document.getElementById('seek-position');
const seekTrack = document.getElementById('seek-track');
const seekTime = document.getElementById('seek-time');
let draggingSeek = false;
let waitingSeek = false;
let seekTimeout;
let lastSeekRevision = Number(document.querySelector('.air-top')?.dataset.seekRevision || 0);
player.volume = 0.8;

function formatTime(seconds) {
  const value = Math.round(Number(seconds));
  return `${String(Math.floor(value / 60)).padStart(2, '0')}:${String(value % 60).padStart(2, '0')}`;
}
function syncSeek() {
  const air = document.querySelector('.air-top');
  if (!air) return;
  const revision = Number(air.dataset.seekRevision);
  if (revision !== lastSeekRevision) {
    lastSeekRevision = revision;
    waitingSeek = false;
    clearTimeout(seekTimeout);
    // Reconnect browser audio after a confirmed jump to discard its old buffer.
    if (connected) {
      playerMessage.textContent = 'Seeking…';
      player.src = `/radio.mp3?seek=${revision}`;
      player.play().catch(error => {
        if (connected && error.name !== 'AbortError') stopListening('Could not resume playback after seeking.');
      });
    }
  }
  if (waitingSeek && air.dataset.track !== seekTrack.value) waitingSeek = false;
  if (draggingSeek || waitingSeek) return;
  const duration = Number(air.dataset.duration);
  const position = Math.min(duration, Number(air.dataset.position));
  seekRange.max = duration;
  seekRange.value = position;
  seekRange.disabled = !duration || !['streaming', 'paused'].includes(air.dataset.state);
  seekTrack.value = air.dataset.track;
  seekTime.value = `${formatTime(position)} / ${formatTime(duration)}`;
  seekRange.setAttribute('aria-valuetext', seekTime.value);
}
seekRange.addEventListener('pointerdown', () => { draggingSeek = true; });
seekRange.addEventListener('input', () => {
  draggingSeek = true;
  seekTime.value = `${formatTime(seekRange.value)} / ${formatTime(seekRange.max)}`;
});
seekRange.addEventListener('pointerup', () => { draggingSeek = false; });
seekRange.addEventListener('pointercancel', () => { draggingSeek = false; syncSeek(); });
seekRange.addEventListener('change', () => { draggingSeek = false; });
syncSeek();

function stopListening(message = 'Connect to the shared stream') {
  connected = false;
  player.pause();
  player.removeAttribute('src');
  player.load(); // Release the streaming connection, including on pause.
  listen.textContent = '▶ Listen live';
  playerMessage.textContent = message;
}
listen.addEventListener('click', async () => {
  if (connected) { stopListening(); return; }
  connected = true;
  listen.textContent = '■ Disconnect';
  playerMessage.textContent = 'Connecting…';
  player.src = '/radio.mp3';
  try { await player.play(); }
  catch (error) { if (connected && error.name !== 'AbortError') stopListening('Could not connect. Check stream availability and the listener limit.'); }
});
player.addEventListener('playing', () => { playerMessage.textContent = 'You are listening to the shared stream'; });
player.addEventListener('waiting', () => { if (connected) playerMessage.textContent = 'Buffering…'; });
player.addEventListener('error', () => { if (connected) stopListening('The stream is unavailable or the listener limit has been reached.'); });
player.addEventListener('ended', () => { if (connected) stopListening('The stream connection has ended.'); });
document.getElementById('volume').addEventListener('input', event => { player.volume = Number(event.target.value); });
document.getElementById('files').addEventListener('change', event => {
  const files = Array.from(event.target.files);
  document.getElementById('selection').textContent = files.length ? `${files.length} files · ${(files.reduce((sum, file) => sum + file.size, 0) / 1048576).toFixed(1)} MB` : 'No files selected';
});

function showError(message) {
  const p = document.createElement('p');
  p.className = 'notice error';
  p.textContent = message;
  document.getElementById('notice').replaceChildren(p);
}
function markFresh() {
  connection.hidden = true;
  clearTimeout(staleTimer);
  staleTimer = setTimeout(() => { connection.hidden = false; }, 8000);
}
markFresh();
document.body.addEventListener('htmx:beforeRequest', event => {
  if (event.detail.elt === seekForm) {
    waitingSeek = true;
    clearTimeout(seekTimeout);
    seekTimeout = setTimeout(() => { waitingSeek = false; syncSeek(); }, 7000);
  }
  if (event.detail.elt === form) {
    progressBox.hidden = false;
    progress.value = 0;
    uploadState.textContent = 'Uploading…';
  }
});
form.addEventListener('htmx:xhr:progress', event => {
  const percent = event.detail.total ? Math.round(event.detail.loaded / event.detail.total * 100) : 0;
  progress.value = percent;
  uploadState.textContent = percent === 100 ? 'Files received. Validating MP3 files…' : `Uploading: ${percent}%`;
});
document.body.addEventListener('htmx:beforeSwap', event => {
  // Display the server's escaped HTML error messages, retaining HTTP error codes.
  if (event.detail.target?.id === 'notice' && event.detail.xhr.status >= 400) {
    event.detail.shouldSwap = true;
    event.detail.isError = false;
  }
});
document.body.addEventListener('htmx:afterRequest', event => {
  if (event.detail.elt === seekForm && event.detail.xhr.status !== 202) {
    waitingSeek = false;
    clearTimeout(seekTimeout);
    syncSeek();
  }
  if (event.detail.elt.id === 'air-status' && event.detail.successful) markFresh();
  if (event.detail.elt === form) {
    progressBox.hidden = true;
    if (event.detail.xhr.status === 201) {
      form.reset();
      document.getElementById('selection').textContent = 'No files selected';
    }
  }
});
for (const eventName of ['htmx:sendError', 'htmx:timeout']) {
  document.body.addEventListener(eventName, event => {
    if (event.detail.elt.id === 'air-status') connection.hidden = false;
    else showError('Cannot reach the server. Check your connection and try again.');
    if (event.detail.elt === form) progressBox.hidden = true;
  });
}
document.body.addEventListener('htmx:afterSwap', event => {
  if (event.detail.target?.id === 'air-status') {
    syncSeek();
    const air = document.querySelector('.air-top');
    const active = air?.dataset.track;
    document.getElementById('next-track').disabled = !active || !['streaming', 'paused'].includes(air?.dataset.state);
    document.querySelectorAll('.file-row').forEach(row => {
      const current = row.querySelector('.file-info strong').textContent === active;
      row.classList.toggle('current', current);
      row.querySelector('.delete').disabled = current;
      row.querySelector('.delete').title = current ? 'Wait for the current track to change' : '';
      const label = row.querySelector('.playing-label');
      if (!current && label) label.remove();
      if (current && !label) {
        const badge = document.createElement('span');
        badge.className = 'playing-label';
        badge.textContent = ' · Current track';
        row.querySelector('.file-info > span').append(badge);
      }
    });
  }
});

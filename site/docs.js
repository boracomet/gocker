// Copy buttons, the part of the page you are reading, and a menu that is closed on phones. Everything works without this file, too.
for (const box of document.querySelectorAll('.code')) {
  const text = box.querySelector('code').textContent, b = document.createElement('button');
  b.type = 'button'; b.textContent = 'Copy';
  b.onclick = async () => {
    try { await navigator.clipboard.writeText(text); b.textContent = 'Copied'; } catch { getSelection().selectAllChildren(box.querySelector('code')); b.textContent = 'Selected'; }
    setTimeout(() => { b.textContent = 'Copy'; }, 1800);
  };
  if (!text.includes('\n')) box.classList.add('one');
  box.append(b);
}
const menu = document.querySelector('.docs-menu details');
if (menu && matchMedia('(max-width: 800px)').matches) menu.open = false;
const parts = new Map([...document.querySelectorAll('.docs-parts a')].map((a) => [a.hash.slice(1), a]));
if (parts.size) {
  const heads = [...document.querySelectorAll('article h2')];
  const show = () => {
    const now = heads.findLast((h) => h.getBoundingClientRect().top < 140) || heads[0];
    for (const [id, a] of parts) a.classList.toggle('now', id === now.id);
  };
  addEventListener('scroll', show, { passive: true }); show();
}

'use strict';
// Language and theme. Loaded in <head> before app.js, so the theme is set
// before the first paint and t() is ready when app.js builds its constants.
//
// Korean is the source language: t('한국어 문장') looks the sentence up in the
// current language's table and falls back to the Korean text. {name} marks a
// value filled in from vars.

const LANGS = [['ko', '한국어'], ['en', 'English'], ['ja', '日本語']];
const LOCALES = { ko: 'ko-KR', en: 'en-US', ja: 'ja-JP' };
const THEMES = ['auto', 'light', 'dark'];

const store = {
  get(k) { try { return localStorage.getItem(k); } catch (_) { return null; } },
  set(k, v) { try { localStorage.setItem(k, v); } catch (_) { /* private mode */ } },
};

const LANG = (() => {
  const saved = store.get('mon.lang');
  if (LANGS.some(([k]) => k === saved)) return saved;
  for (const l of navigator.languages || [navigator.language || '']) {
    const k = String(l).slice(0, 2).toLowerCase();
    if (LANGS.some(([c]) => c === k)) return k;
  }
  return 'en';
})();
const LOCALE = LOCALES[LANG];
document.documentElement.lang = LANG;

function setLang(k) {
  if (k === LANG) return;
  store.set('mon.lang', k);
  location.reload(); // every label is rebuilt in the new language
}

// ------------------------------------------------------------------ theme --

const darkQuery = window.matchMedia('(prefers-color-scheme: dark)');
let themePref = THEMES.includes(store.get('mon.theme')) ? store.get('mon.theme') : 'auto';
const themeListeners = [];
function applyTheme() {
  const dark = themePref === 'dark' || (themePref === 'auto' && darkQuery.matches);
  const want = dark ? 'dark' : 'light';
  if (document.documentElement.dataset.theme === want) return;
  document.documentElement.dataset.theme = want;
  themeListeners.forEach(fn => fn(want));
}
function setTheme(p) {
  themePref = p;
  store.set('mon.theme', p);
  applyTheme();
}
darkQuery.addEventListener?.('change', applyTheme);
applyTheme();

// -------------------------------------------------------------- translate --

const I18N = {
  en: {
    // top bar & common
    '전체': 'All', '알림': 'Alerts', '설정': 'Settings', '실시간 연결 상태': 'Live connection',
    '실시간': 'Live', '연결 끊김': 'Disconnected', '연결 중': 'Connecting',
    '로그인이 필요합니다': 'Please sign in', '요청 실패 ({n})': 'Request failed ({n})',
    '{n}초': '{n}s', '{d}일 {h}시간': '{d}d {h}h', '{h}시간 {m}분': '{h}h {m}m', '{m}분': '{m}m',
    '{d} 전': '{d} ago', '수신 기록 없음': 'never reported',
    '서버에 연결할 수 없습니다: {e}': 'Cannot reach the server: {e}',
    '화면': 'Display', '언어': 'Language', '테마': 'Theme', '자동': 'Auto', '라이트': 'Light', '다크': 'Dark',
    '테마: {t}': 'Theme: {t}', '이 브라우저에만 저장됩니다.': 'Saved in this browser only.', '자동 (시스템 설정을 따름)': 'Auto (follows the system)',
    // auth
    '계정 만들기': 'Create account', '로그인': 'Sign in', '비밀번호가 서로 다릅니다': 'Passwords do not match',
    '관리자 계정 만들기': 'Create admin account',
    '처음 실행했습니다. 대시보드에 로그인할 계정을 만드세요.': 'First run. Create the account you will use to sign in to the dashboard.',
    '아이디': 'Username', '비밀번호 (10자 이상)': 'Password (10+ characters)', '비밀번호': 'Password', '비밀번호 확인': 'Confirm password',
    // overview
    '에이전트를 설치한 서버가 없습니다. "호스트 추가"로 연결하세요.': 'No servers with an agent yet. Connect one with "Add host".',
    '등록된 Synology NAS가 없습니다. "Synology NAS 추가"로 연결하세요.': 'No Synology NAS yet. Connect one with "Add Synology NAS".',
    '표시할 호스트가 없습니다': 'No hosts to show',
    '오른쪽 위 "호스트 추가"로 에이전트를 연결하거나 Synology NAS를 추가하세요.': 'Use "Add host" at the top right to connect an agent, or add a Synology NAS.',
    '온라인 호스트': 'Hosts online', '발생 중인 알림': 'Open alerts', '실행 중인 컨테이너': 'Running containers',
    '전체 호스트': 'All hosts', 'Synology NAS 추가': 'Add Synology NAS', '호스트 추가': 'Add host',
    '메모리': 'Memory', '디스크': 'Disk', '정보 수신 전': 'waiting for first report', '네트워크': 'Network',
    '디스크 I/O': 'Disk I/O', '온도': 'Temp', '전력': 'Power', '컨테이너': 'Containers',
    '{a} / {b} 실행': '{a} / {b} running', '가동 {d}': 'up {d}', '오프라인 · {ago}': 'offline · {ago}',
    '시계 차이': 'Clock skew',
    '이 호스트의 시계가 서버보다 {d} 늦습니다. 2분 넘게 차이 나면 전송이 거부되니 에이전트 머신의 시간 동기화(NTP)를 확인하세요.':
      'This host\'s clock is {d} behind the server. Reports are rejected once it is off by more than 2 minutes, so check time sync (NTP) on the agent machine.',
    '이 호스트의 시계가 서버보다 {d} 빠릅니다. 2분 넘게 차이 나면 전송이 거부되니 에이전트 머신의 시간 동기화(NTP)를 확인하세요.':
      'This host\'s clock is {d} ahead of the server. Reports are rejected once it is off by more than 2 minutes, so check time sync (NTP) on the agent machine.',
    // enroll
    '에이전트 연결을 기다리는 중…': 'Waiting for the agent to connect…',
    '✓ "{name}" 등록됨 · 수신 중': '✓ "{name}" enrolled · receiving',
    '이 기기에 Docker가 있습니다.': 'This machine runs Docker.', '컨테이너도 보기': 'Show containers too', '✓ 컨테이너도 수집합니다.': '✓ Containers are collected too.',
    '✓ "{name}" 등록됨 · 이제 run을 실행하세요': '✓ "{name}" enrolled · now start it with run',
    '운영체제': 'System', 'ARM 32비트': 'ARM 32-bit',
    'CPU를 모르면 대상 머신에서 uname -m을 실행하세요. aarch64는 ARM64(라즈베리파이), armv7l은 ARM 32비트(32비트 라즈베리파이 OS)입니다.':
      'Not sure about the CPU? Run uname -m on the target machine: aarch64 is ARM64 (Raspberry Pi), armv7l is ARM 32-bit (32-bit Raspberry Pi OS).',
    '내려받은 파일의 SHA-256이 다릅니다': 'SHA-256 of the downloaded file does not match',
    'PowerShell을 "관리자 권한으로 실행"한 뒤 붙여넣으세요. 내려받은 파일의 SHA-256을 확인하고, Program Files에 설치해 Windows 서비스로 시작합니다.':
      'Open PowerShell with "Run as administrator" and paste this. It checks the SHA-256 of the download, installs into Program Files and starts a Windows service.',
    '이 서버에는 {file} 파일이 없습니다. 실행 파일을 대상 머신에 직접 복사한 뒤 관리자 PowerShell에서 위 명령을 실행하세요.':
      'This server has no {file}. Copy the binary to the target machine yourself, then run the command above in an administrator PowerShell.',
    '서버 인증서 지문과 파일의 SHA-256을 확인한 뒤 등록하고 서비스(systemd/launchd)로 시작합니다.':
      'Checks the server certificate pin and the file\'s SHA-256, then enrolls and starts a service (systemd/launchd).',
    '이 서버에는 {file} 파일이 없습니다. 실행 파일을 대상 머신에 직접 복사한 뒤 위 명령을 실행하세요.':
      'This server has no {file}. Copy the binary to the target machine yourself, then run the command above.',
    '대상 머신에서 아래 명령을 실행하세요. 토큰은 1회용이며 ': 'Run this command on the target machine. The token works once and is valid until ',
    '까지 유효합니다.': '.',
    '에이전트는 수집 포트 ': 'The agent connects to the agent port ',
    '로 접속합니다. 이 포트는 대상 머신에서 열려 있어야 합니다.': '. The target machine must be able to reach it.',
    '✓ 복사했습니다': '✓ Copied', '복사하지 못했습니다. 위 명령을 직접 선택해 복사하세요.': 'Could not copy. Select the command above and copy it yourself.',
    '서버와 연결이 끊겼습니다. 화면의 값은 {time}에 멈춰 있습니다. 다시 연결하는 중…': 'Lost the connection to the server. These numbers are from {time}. Reconnecting…',
    '서버에 연결하지 못하고 있습니다. 다시 연결하는 중…': 'Cannot reach the server. Reconnecting…',
    '명령 복사': 'Copy command', '닫기': 'Close',
    '처리하지 못했습니다': 'That did not work', '만들기': 'Create', '버리기': 'Discard',
    // NAS
    'http:// 주소는 DSM 관리자 비밀번호가 암호화 없이 전송됩니다. 가능하면 https://(기본 5001 포트)를 쓰세요.':
      'With http:// the DSM admin password travels unencrypted. Use https:// (port 5001 by default) if you can.',
    '저장': 'Save', '추가': 'Add', '연결 확인 중…': 'Checking connection…',
    '전에 확인한 인증서와 다릅니다.': 'This is not the certificate you confirmed before.',
    '이 NAS는 자체 서명 인증서를 씁니다. DSM ': 'This NAS uses a self-signed certificate. Check in DSM ',
    '제어판 → 보안 → 인증서': 'Control Panel → Security → Certificate',
    '에서 지문(SHA-256)이 같은지 확인한 뒤 신뢰하세요. 이후로는 이 인증서만 허용합니다.':
      ' that the SHA-256 fingerprint matches, then trust it. From then on only this certificate is accepted.',
    '이 인증서를 신뢰하고 계속': 'Trust this certificate and continue', 'NAS 연결 수정': 'Edit NAS connection',
    'NAS에는 아무것도 설치하지 않습니다. 서버가 DSM API로 10초마다(보는 중에는 1초마다) 상태를 읽습니다.':
      'Nothing is installed on the NAS. The server reads its status over the DSM API every 10 s (every 1 s while you watch).',
    'DSM 주소': 'DSM address',
    'DSM 계정 (administrators 그룹, 2단계 인증 끔 — 모니터링 전용 계정 권장)': 'DSM account (administrators group, 2-step verification off — a dedicated account is best)',
    '비밀번호 (다시 입력)': 'Password (enter again)', '취소': 'Cancel',
    // charts & ranges
    '시각': 'Time', '1시간': '1h', '6시간': '6h', '24시간': '24h', '7일': '7d', '30일': '30d', '1년': '1y',
    // host page
    '키 교체 대기 중': 'Key change pending', '비밀키 재발급': 'Rotate secret key',
    '에이전트가 다음 전송 때 새 키로 바꿉니다': 'The agent switches to the new key on its next report',
    '← 호스트': '← Hosts', '이름 변경': 'Rename', '삭제': 'Delete', '새 이름': 'New name',
    '"{name}"의 비밀키를 새로 발급할까요?\n에이전트가 다음 전송 때 새 키를 받아 저장하고, 그 순간부터 이전 키는 쓸 수 없습니다. 재설치는 필요 없습니다.\n유출된 키의 사본은 이것으로 막히지만, 누군가 그 키로 이미 전송하고 있다면 새 키를 먼저 받아 갈 수 있습니다. 침해가 의심되면 호스트를 삭제하고 다시 등록하세요.':
      'Issue a new secret key for "{name}"?\nThe agent receives and saves it on its next report; from then on the old key stops working. No reinstall needed.\nThis locks out a leaked copy of the key, but someone already sending with it could pick up the new key first. If you suspect a compromise, delete the host and enroll it again.',
    '"{name}"를 삭제할까요?\n기록도 모두 지워지고, 이 호스트의 에이전트는 다시 등록해야 합니다.':
      'Delete "{name}"?\nAll its history is removed too, and its agent has to be enrolled again.',
    '부하 (1분)': 'Load (1 min)', 'CPU 온도': 'CPU temp', '네트워크 ↓/↑': 'Network ↓/↑', '디스크 읽기/쓰기': 'Disk read/write',
    '사용률': 'Usage', '수신': 'Received', '송신': 'Sent', '읽기': 'Read', '쓰기': 'Write',
    '코어별 사용률': 'Per-core usage', '성능 코어': 'Performance cores', '효율 코어': 'Efficiency cores', '저전력 효율 코어': 'Low-power efficiency cores',
    '{label} {n}개': '{label}: {n}', '{label} {n}스레드': '{label}: {n} threads', '평균 ': 'avg ', '{n}스레드 평균 {p}': '{n} threads, avg {p}',
    '센서': 'Sensors', '이름': 'Name', '값': 'Value', '마운트': 'Mount', '장치': 'Device', '파일시스템': 'Filesystem',
    '사용': 'Used', '전체#size': 'Total', '네트워크 인터페이스': 'Network interfaces', '주소': 'Address',
    '디스크 상태 (S.M.A.R.T.)': 'Disk health (S.M.A.R.T.)', '모델': 'Model', '상태': 'Status', '사용 시간': 'Power-on',
    '수명 사용': 'Wear', '불량/재할당': 'Bad/realloc', '{model} · {c}코어 {th}스레드': '{model} · {c} cores {th} threads',
    '가동': 'Uptime', '에이전트': 'Agent', '수신 중': 'receiving', '대기 중 (깨우지 않음)': 'standby (not woken)',
    '정상': 'OK', '검사 실패': 'FAILED', '{n}시간': '{n} h',
    // docker
    '이미지': 'Image', '디스크 R/W': 'Disk R/W', '호스트': 'Host', '실행 중': 'Running',
    'CPU (전체 코어 기준)': 'CPU (of all cores)', '메모리 합계': 'Memory total',
    '추가된 Docker가 없습니다': 'No Docker hosts added',
    '오른쪽 위 "Docker 추가"에서 Docker가 감지된 호스트를 골라 추가하세요.': 'Use "Add Docker" at the top right and pick a host where Docker was detected.',
    '← Docker 전체': '← All Docker', 'Docker 추가': 'Add Docker', 'Docker 화면으로': 'Go to Docker', '제거': 'Remove',
    '"{name}"의 Docker 수집을 멈추고 목록에서 뺄까요?\n지금까지의 컨테이너 기록은 남습니다.':
      'Stop collecting Docker on "{name}" and remove it from the list?\nContainer history recorded so far is kept.',
    '실행 {a} / 전체 {b}': '{a} running / {b} total', '오프라인': 'Offline', 'CPU {cpu} · 메모리 {mem}': 'CPU {cpu} · memory {mem}',
    '추가됨': 'Added', 'Docker 없음': 'No Docker',
    '컨테이너를 볼 호스트를 고르세요. 에이전트가 Docker를 감지한 호스트만 추가할 수 있습니다. 추가하면 몇 초 안에 수집을 시작하고, 따로 설치하거나 포트를 열 필요는 없습니다.':
      'Pick the hosts whose containers you want to see. Only hosts where the agent detected Docker can be added. Collection starts within seconds; nothing to install and no port to open.',
    '에이전트를 설치한 호스트가 없습니다. 먼저 "호스트 추가"로 연결하세요.': 'No hosts with an agent yet. Connect one with "Add host" first.',
    '이 호스트에서 지금 이 컨테이너를 찾을 수 없습니다. 기록은 기간을 골라서 볼 수 있습니다.':
      'This container is not on the host right now. Pick a time range to see its history.',
    '프로세스': 'Processes', 'CPU (호스트 전체 {n}코어 기준)': 'CPU (of all {n} host cores)', '프로세스 수': 'Process count',
    '없음': 'none', '호스트 오프라인 · {ago}': 'host offline · {ago}', '메모리 제한': 'Memory limit',
    '없음 (호스트 전체)': 'none (whole host)', '{n}코어 중 {u}코어 사용': '{u} of {n} cores',
    // alerts
    '디스크 상태': 'Disk health', '볼륨 상태': 'Volume health', '✓ 현재 발생 중인 알림이 없습니다.': '✓ No open alerts.', '아직 기록이 없습니다.': 'Nothing recorded yet.',
    '진행 중': 'ongoing', '종류': 'Kind', '내용': 'Message', '시작': 'Started', '경과': 'Elapsed', '지속': 'Lasted',
    'https://discord.com/api/webhooks/… (비우면 대시보드에만 표시)': 'https://discord.com/api/webhooks/… (leave empty to show on the dashboard only)',
    '발생 중': 'Open', '저장했습니다.': 'Saved.', '규칙': 'Rules',
    '0을 넣으면 그 항목은 끕니다. CPU·메모리·온도는 지속 시간 동안 계속 넘을 때만 알립니다. 잠깐 한 번 기준 아래로 내려간 것으로는 시간을 다시 재지 않습니다.':
      '0 turns a rule off. CPU, memory and temperature alert only when they stay above the limit for the whole duration; a single short dip below it does not restart the timer.',
    'CPU 사용률 (%)': 'CPU usage (%)', '메모리 사용률 (%)': 'Memory usage (%)', '디스크 사용률 (%)': 'Disk usage (%)',
    'CPU 온도 (℃)': 'CPU temp (℃)', '지속 시간 (초)': 'Duration (s)', '오프라인 판정 (초)': 'Offline after (s)',
    '실행 중이던 컨테이너가 멈추면 알림': 'Alert when a running container stops',
    '웹훅 (Discord, Slack, 또는 JSON을 받는 주소)': 'Webhook (Discord, Slack, or any URL that accepts JSON)',
    '웹훅 테스트': 'Test webhook', '보내는 중…': 'Sending…', '테스트 메시지를 보냈습니다.': 'Test message sent.', '최근 기록': 'Recent history',
    // settings
    '지금 쓰는 비밀번호': 'Your current password', '10자 이상': '10+ characters', '한 번 더 입력': 'Type it again',
    '비밀번호 변경': 'Change password', '새 비밀번호는 10자 이상이어야 합니다': 'The new password must be at least 10 characters',
    '지금 비밀번호와 같습니다': 'Same as the current password', '확인 입력이 다릅니다': 'Confirmation does not match',
    '변경 중…': 'Changing…', '✓ 변경했습니다. 다른 기기의 로그인은 모두 종료됐습니다.': '✓ Changed. All other sessions were signed out.',
    '현재 비밀번호': 'Current password', '새 비밀번호': 'New password', '새 비밀번호 확인': 'Confirm new password',
    '계정': 'Account', '관리자': 'Administrator', '로그아웃': 'Sign out', '에이전트 통신': 'Agent connection',
    '불러오는 중…': 'Loading…',
    '에이전트는 대시보드와 다른 수집 포트로, 이 서버가 만든 인증서로 암호화해 접속합니다. 에이전트는 설치할 때 받은 인증서 지문만 믿고, 요청마다 호스트 비밀키로 서명합니다(키 자체는 보내지 않음).':
      'Agents connect to a separate agent port, encrypted with a certificate this server created. An agent trusts only the certificate pin it got at install, and signs every request with its host key (the key itself is never sent).',
    '수집 주소': 'Agent URL', '인증서 지문': 'Certificate pin', '인증서 만료': 'Certificate expires', '접속 허용 대역': 'Allowed networks',
    '제한 없음 (.env의 MON_AGENT_ALLOW로 제한)': 'Any (restrict with MON_AGENT_ALLOW in .env)', '인증서 교체': 'Change certificate',
    '인증서 키가 유출됐다고 의심될 때 씁니다. 새 인증서를 준비하면 에이전트들이 다음 전송 때 새 지문을 받아 둡니다. 모두 받은 뒤 전환하면 재설치 없이 바뀝니다. 다만 유출된 키로 지금 통신을 가로채고 있는 쪽까지 막지는 못합니다. 그런 정황이 있으면 전환한 뒤 호스트를 삭제하고 에이전트를 다시 등록하세요.':
      'Use this if you suspect the certificate key leaked. Prepare a new certificate and agents pick up its pin on their next report. Once all have it, switch over — no reinstall needed. This does not stop someone already intercepting traffic with the leaked key; if you suspect that, switch, then delete the hosts and enroll their agents again.',
    '새 인증서 준비': 'Prepare new certificate', '새 지문': 'New pin', '준비된 호스트': 'Hosts ready',
    '아직 못 받은 호스트: ': 'Not ready yet: ', ' (꺼짐)': ' (off)', '준비한 새 인증서를 버릴까요?': 'Discard the prepared certificate?', '전환': 'Switch',
    '{n}개 호스트가 새 지문을 아직 받지 못했습니다.\n지금 전환하면 그 호스트들은 접속이 끊기고 에이전트를 다시 설치해야 합니다. 전환할까요?':
      '{n} host(s) do not have the new pin yet.\nIf you switch now they lose their connection and need their agent reinstalled. Switch anyway?',
    '새 인증서로 전환할까요? 이후 새로 설치하는 에이전트는 새 지문을 씁니다.': 'Switch to the new certificate? Agents installed from now on use the new pin.',
    '그래도 전환할까요?': 'Switch anyway?',

    // ---- messages from the server (errors, alerts)
    '아이디는 1~64자여야 합니다': 'Username must be 1–64 characters', '비밀번호가 너무 깁니다': 'Password is too long',
    '이미 계정이 있습니다': 'An account already exists', '해당 계정이 없습니다': 'No such account',
    '로그인 시도가 너무 많습니다. 5분 후 다시 시도하세요': 'Too many sign-in attempts. Try again in 5 minutes',
    '아이디 또는 비밀번호가 올바르지 않습니다': 'Wrong username or password',
    '사용률 기준은 0~100 사이여야 합니다 (0 = 끄기)': 'Usage limits must be 0–100 (0 = off)',
    '온도 기준은 0~150 사이여야 합니다 (0 = 끄기)': 'Temperature limit must be 0–150 (0 = off)',
    '시간은 0~86400초 사이여야 합니다': 'Durations must be 0–86400 s', '오프라인 기준은 20초 이상이어야 합니다': 'Offline limit must be at least 20 s',
    '웹훅 주소는 http(s)://로 시작해야 합니다': 'Webhook URL must start with http(s)://', '웹훅 주소가 없습니다': 'No webhook URL',
    '에이전트 응답 없음': 'Agent not responding', '현재 비밀번호가 올바르지 않습니다': 'Current password is wrong',
    '호스트가 없습니다': 'No such host', '이름은 1~64자여야 합니다': 'Name must be 1–64 characters',
    '이 호스트에서는 Docker가 감지되지 않았습니다': 'Docker was not detected on this host',
    '에이전트로 등록된 호스트만 비밀키를 바꿀 수 있습니다': 'Only agent hosts have a secret key to rotate',
    '이미 비밀키 교체를 기다리는 중입니다. 에이전트가 다음 전송 때 새 키로 바꿉니다': 'A key change is already pending. The agent switches on its next report',
    '이미 새 인증서를 준비했습니다': 'A new certificate is already prepared', '준비한 새 인증서가 없습니다': 'No new certificate is prepared',
    '서버 오류': 'Server error', '허용되지 않은 출처의 요청입니다': 'Request from a disallowed origin',
    '서버에 MON_SECRET_KEY가 설정되지 않아 NAS 비밀번호를 저장할 수 없습니다': 'MON_SECRET_KEY is not set on the server, so the NAS password cannot be stored',
    '저장된 비밀번호가 손상됐습니다': 'The stored password is damaged',
    '저장된 비밀번호를 풀 수 없습니다 (MON_SECRET_KEY가 바뀌었다면 연결 정보를 다시 입력하세요)': 'Cannot decrypt the stored password (if MON_SECRET_KEY changed, enter the connection again)',
    'NAS가 인증서를 보내지 않았습니다': 'The NAS sent no certificate',
    'DSM 로그인 실패: 아이디 또는 비밀번호가 틀렸습니다': 'DSM sign-in failed: wrong username or password',
    'DSM 로그인 실패: 비활성화된 계정입니다': 'DSM sign-in failed: the account is disabled',
    'DSM 로그인 실패: 이 계정은 권한이 없습니다': 'DSM sign-in failed: the account has no permission',
    'DSM 로그인 실패: 2단계 인증이 켜진 계정은 쓸 수 없습니다. 모니터링 전용 계정을 만들어 주세요': 'DSM sign-in failed: accounts with 2-step verification cannot be used. Create a dedicated monitoring account',
    'DSM 로그인 실패: 이 서버의 IP가 NAS에서 차단됐습니다 (자동 차단 목록 확인)': 'DSM sign-in failed: the NAS blocked this server\'s IP (check Auto Block)',
    'DSM 권한 부족: 시스템 정보를 읽으려면 administrators 그룹 계정이 필요합니다': 'DSM permission denied: reading system info needs an account in the administrators group',
    'DSM이 세션을 주지 않았습니다': 'DSM returned no session', 'DSM 세션을 유지할 수 없습니다': 'Cannot keep a DSM session',
    'NAS 주소 형식이 올바르지 않습니다 (예: https://nas.lan:5001)': 'Invalid NAS address (e.g. https://nas.lan:5001)',
    'NAS 주소에는 경로를 빼고 입력하세요 (예: https://nas.lan:5001)': 'Enter the NAS address without a path (e.g. https://nas.lan:5001)',
    'DSM 아이디와 비밀번호를 입력하세요': 'Enter the DSM username and password', 'NAS가 없습니다': 'No such NAS',
    'Docker 소켓 권한 없음: 에이전트를 root로 실행하거나 docker 그룹에 추가하세요': 'No permission on the Docker socket: run the agent as root or add it to the docker group',
    '시스템': 'System', '인증서 없음': 'no certificate', '등록 토큰이 유효하지 않거나 만료됐습니다': 'Enrollment token is invalid or expired',
    '(삭제된 호스트)': '(deleted host)', '요청 형식이 올바르지 않습니다': 'Invalid request format',
    '서버가 DB에 연결할 수 없습니다. 잠시 후 다시 시도하세요': 'The server cannot reach its database. Try again shortly',
    '웹훅 주소를 다시 입력하세요': 'Enter the webhook URL again',
    '이 웹훅 주소는 쓸 수 없습니다 (링크 로컬·메타데이터 주소)': 'This webhook URL is not allowed (link-local or metadata address)',
    '웹훅 주소에 연결할 수 없습니다 (자세한 원인은 서버 로그에 있습니다)': 'Cannot reach the webhook URL (details are in the server log)',
    'NAS에 연결할 수 없습니다. 주소와 포트를 확인하세요 (자세한 원인은 서버 로그에 있습니다)': 'Cannot reach the NAS. Check the address and port (details are in the server log)',
    '새 인증서를 아직 받지 않은 온라인 에이전트가 있습니다. 바꾸면 이 호스트들은 에이전트를 다시 설치해야 합니다':
      'Some online agents have not received the new certificate yet. If you switch now, those hosts need their agent installed again',
    // patterns (see SERVER_PATTERNS)
    'CPU 사용률 {1}% (기준 {2}%, {3} 이상)': 'CPU usage {1}% (limit {2}% for {3})',
    '메모리 사용률 {1}% (기준 {2}%, {3} 이상)': 'Memory usage {1}% (limit {2}% for {3})',
    'CPU 온도 {1}°C (기준 {2}°C, {3} 이상)': 'CPU temperature {1}°C (limit {2}°C for {3})',
    '디스크 {1} 사용률 {2}% (기준 {3}%)': 'Disk {1} usage {2}% (limit {3}%)',
    '디스크 {1} ({2}) S.M.A.R.T. 검사 실패': 'Disk {1} ({2}) failed S.M.A.R.T.',
    '디스크 {1} ({2}) 상태 이상: {3}': 'Disk {1} ({2}): {3}', '볼륨 {1} 상태 이상: {2}': 'Volume {1}: {2}',
    '스토리지 풀 {1} 상태 이상: {2}': 'Storage pool {1}: {2}', '스토리지 풀 {1}': 'Storage pool {1}',
    // NAS drive and volume states (synology.go)
    '비활성화됨': 'Deactivated', '지원되지 않는 드라이브': 'Unsupported drive', '다른 풀의 드라이브': 'Drive of another pool', '경고': 'Warning',
    '불량 섹터 경고': 'Bad sector warning', '수명 경고': 'Lifespan warning', 'S.M.A.R.T. 테스트 중': 'S.M.A.R.T. test running', '성능 테스트 중': 'Benchmark running',
    '삭제 중': 'Erasing', '상태를 알 수 없음': 'State unknown', '시스템 파티션 실패': 'System partition failed', '저하됨': 'Degraded', '고장': 'Crashed', '위험': 'Critical',
    '고장 임박': 'Failing', '비정상': 'Abnormal', '테스트 실패': 'Test failed', '접근 오류': 'Access error', '드라이브 슬롯이 꺼짐': 'Drive slot disabled',
    '성능 저하 (드라이브 이상)': 'Degraded (drive failed or missing)', '손상 가능성': 'Potentially crashed', 'SSD 캐시를 찾을 수 없음': 'SSD cache missing',
    '읽기 전용': 'Read-only', '손상됨': 'Crashed', '조합 실패': 'Assembly failed', '드라이브를 찾을 수 없음': 'Drives missing', '볼륨을 찾을 수 없음': 'Volume missing',
    '주의': 'Attention', '메타데이터 공간 부족': 'Low metadata space', '비정상 종료 감지': 'Improper shutdown detected', '파일 시스템 오류': 'File system error',
    '불량 섹터': 'Bad sectors', '최적화 필요': 'Not optimized', '호환되지 않는 드라이브': 'Incompatible drive', '다른 NAS에서 옮긴 드라이브': 'Drive moved from another NAS',
    '조합 대기': 'Ready to assemble', '다른 NAS의 풀': 'Pool of another NAS', '복구 중': 'Repairing', '드라이브 교체 중': 'Replacing a drive',
    '데이터 스크러빙 중': 'Data scrubbing', '최적화 중': 'Optimizing', '확장 중': 'Expanding', 'RAID 변경 중': 'Changing RAID type', '검사 중': 'Checking',
    '조합 중': 'Assembling', '만드는 중': 'Creating', '제거 중': 'Deleting', '분리 중': 'Ejecting', '조각 모음 중': 'Defragmenting', '작업 중': 'Task running',
    '컨테이너 {1} 중지됨 ({2})': 'Container {1} stopped ({2})',
    '비밀번호는 {1}자 이상이어야 합니다': 'Password must be at least {1} characters',
    'NAS 인증서를 신뢰할 수 없습니다 (자체 서명). 지문을 확인하고 신뢰해 주세요: {1}': 'The NAS certificate is not trusted (self-signed). Check its fingerprint and trust it: {1}',
    'NAS 인증서가 바뀌었습니다 (지문 {1}). 의도한 변경이면 연결 정보를 다시 저장하세요': 'The NAS certificate changed (fingerprint {1}). If that was intended, save the connection again',
    'NAS에 연결할 수 없습니다: {1}': 'Cannot reach the NAS: {1}',
    'DSM 오류 {1}': 'DSM error {1}', 'DSM 응답 {1}': 'DSM answered {1}', 'DSM 응답을 해석할 수 없습니다: {1}': 'Cannot parse the DSM response: {1}',
    '전송 실패: {1}': 'Send failed: {1}', '응답 {1}': 'response {1}',
    '작게 (1/3)': 'Small (1/3)',
    '중간 (1/2)': 'Medium (1/2)',
    '크게 (2/3)': 'Large (2/3)',
    '전체 너비': 'Full width',
    '네트워크 수신': 'Network in',
    '네트워크 송신': 'Network out',
    '디스크 읽기': 'Disk read',
    '디스크 쓰기': 'Disk write',
    '새 대시보드': 'New dashboard',
    '대시보드': 'Dashboards',
    '대시보드가 없습니다': 'No dashboards yet',
    '"새 대시보드"를 만들고, 보고 싶은 호스트·컨테이너의 지표를 숫자나 그래프로 골라 배치하세요.': 'Create a "New dashboard" and lay out the host and container metrics you want as numbers or charts.',
    '위젯 {n}개': '{n} widgets',
    '위젯 추가': 'Add widget',
    '← 대시보드': '← Dashboards',
    '대시보드 "{name}"를 삭제할까요?': 'Delete the dashboard "{name}"?',
    '편집 완료': 'Done',
    '편집': 'Edit',
    '위젯이 없습니다': 'No widgets yet',
    '"위젯 추가"로 숫자나 그래프를 넣으세요.': 'Use "Add widget" to place a number or a chart.',
    '"편집"을 누른 뒤 "위젯 추가"로 숫자나 그래프를 넣으세요.': 'Press "Edit", then "Add widget" to place a number or a chart.',
    '앞으로': 'Move earlier',
    '뒤로': 'Move later',
    '수정': 'Edit',
    '이 위젯을 삭제할까요?': 'Delete this widget?',
    '비우면 자동': 'automatic if empty',
    '기간': 'Range',
    '그래프': 'Chart',
    '숫자': 'Number',
    '고를 수 있는 대상이 없습니다': 'Nothing to choose from',
    '{n}개 선택 (최대 {max}개, 둘 이상이면 한 그래프에 겹쳐 그립니다)': '{n} selected (up to {max}; two or more are drawn together in one chart)',
    '대상을 하나 이상 고르세요': 'Choose at least one target',
    '한 그래프의 대상은 최대 {n}개입니다': 'A chart can show at most {n} targets',
    '위젯 수정': 'Edit widget',
    '형태': 'Type',
    '대상': 'Targets',
    '지표': 'Metric',
    '크기': 'Size',
    '그래프 옆의 숫자 위젯은 윗줄이 차면 아랫줄에 이어서 놓입니다.': 'Numbers beside a chart go on in a second line once the first is full.',
    '제목 (선택)': 'Title (optional)',
    '대시보드 이름은 1~64자여야 합니다': 'A dashboard name must be 1–64 characters',
    '위젯은 대시보드마다 최대 48개입니다': 'A dashboard can have at most 48 widgets',
    '위젯 ID가 올바르지 않습니다': 'Invalid widget ID',
    '위젯 제목은 64자까지입니다': 'A widget title can be at most 64 characters',
    '위젯 크기가 올바르지 않습니다': 'Invalid widget size',
    '숫자 위젯은 대상이 하나여야 합니다': 'A number widget shows exactly one target',
    '그래프 위젯의 대상은 1~8개입니다': 'A chart widget shows 1–8 targets',
    '그래프 기간이 올바르지 않습니다': 'Invalid chart range',
    '위젯 종류가 올바르지 않습니다': 'Invalid widget type',
    '위젯 대상이 올바르지 않습니다': 'Invalid widget target',
    '한 위젯에 호스트와 컨테이너를 섞을 수 없습니다': 'A widget cannot mix hosts and containers',
    '이 대상에 쓸 수 없는 지표입니다': 'This metric is not available for that target',
    '대시보드는 최대 50개입니다': 'You can have at most 50 dashboards',
    'P코어': 'P-core', 'E코어': 'E-core', '평균': 'avg', '최고': 'max',
  },

  ja: {
    '전체': 'すべて', '알림': 'アラート', '설정': '設定', '실시간 연결 상태': 'ライブ接続の状態',
    '실시간': 'ライブ', '연결 끊김': '切断', '연결 중': '接続中',
    '로그인이 필요합니다': 'ログインしてください', '요청 실패 ({n})': 'リクエスト失敗 ({n})',
    '{n}초': '{n}秒', '{d}일 {h}시간': '{d}日 {h}時間', '{h}시간 {m}분': '{h}時間 {m}分', '{m}분': '{m}分',
    '{d} 전': '{d}前', '수신 기록 없음': '受信履歴なし',
    '서버에 연결할 수 없습니다: {e}': 'サーバーに接続できません: {e}',
    '화면': '表示', '언어': '言語', '테마': 'テーマ', '자동': '自動', '라이트': 'ライト', '다크': 'ダーク',
    '테마: {t}': 'テーマ: {t}', '이 브라우저에만 저장됩니다.': 'このブラウザにだけ保存されます。', '자동 (시스템 설정을 따름)': '自動 (システム設定に従う)',
    '계정 만들기': 'アカウント作成', '로그인': 'ログイン', '비밀번호가 서로 다릅니다': 'パスワードが一致しません',
    '관리자 계정 만들기': '管理者アカウントの作成',
    '처음 실행했습니다. 대시보드에 로그인할 계정을 만드세요.': '初回起動です。ダッシュボードにログインするアカウントを作成してください。',
    '아이디': 'ユーザー名', '비밀번호 (10자 이상)': 'パスワード (10文字以上)', '비밀번호': 'パスワード', '비밀번호 확인': 'パスワード (確認)',
    '에이전트를 설치한 서버가 없습니다. "호스트 추가"로 연결하세요.': 'エージェントを入れたサーバーがありません。「ホスト追加」から接続してください。',
    '등록된 Synology NAS가 없습니다. "Synology NAS 추가"로 연결하세요.': '登録された Synology NAS がありません。「Synology NAS 追加」から接続してください。',
    '표시할 호스트가 없습니다': '表示するホストがありません',
    '오른쪽 위 "호스트 추가"로 에이전트를 연결하거나 Synology NAS를 추가하세요.': '右上の「ホスト追加」でエージェントを接続するか、Synology NAS を追加してください。',
    '온라인 호스트': 'オンラインのホスト', '발생 중인 알림': '発生中のアラート', '실행 중인 컨테이너': '実行中のコンテナ',
    '전체 호스트': 'すべてのホスト', 'Synology NAS 추가': 'Synology NAS 追加', '호스트 추가': 'ホスト追加',
    '메모리': 'メモリ', '디스크': 'ディスク', '정보 수신 전': '情報の受信待ち', '네트워크': 'ネットワーク',
    '디스크 I/O': 'ディスク I/O', '온도': '温度', '전력': '電力', '컨테이너': 'コンテナ',
    '{a} / {b} 실행': '{a} / {b} 実行中', '가동 {d}': '稼働 {d}', '오프라인 · {ago}': 'オフライン · {ago}',
    '시계 차이': '時計のずれ',
    '이 호스트의 시계가 서버보다 {d} 늦습니다. 2분 넘게 차이 나면 전송이 거부되니 에이전트 머신의 시간 동기화(NTP)를 확인하세요.':
      'このホストの時計はサーバーより {d} 遅れています。2分以上ずれると送信が拒否されるので、エージェントのマシンの時刻同期 (NTP) を確認してください。',
    '이 호스트의 시계가 서버보다 {d} 빠릅니다. 2분 넘게 차이 나면 전송이 거부되니 에이전트 머신의 시간 동기화(NTP)를 확인하세요.':
      'このホストの時計はサーバーより {d} 進んでいます。2分以上ずれると送信が拒否されるので、エージェントのマシンの時刻同期 (NTP) を確認してください。',
    '에이전트 연결을 기다리는 중…': 'エージェントの接続を待っています…',
    '✓ "{name}" 등록됨 · 수신 중': '✓「{name}」を登録 · 受信中',
    '이 기기에 Docker가 있습니다.': 'この機器では Docker が動いています。', '컨테이너도 보기': 'コンテナも表示', '✓ 컨테이너도 수집합니다.': '✓ コンテナも収集します。',
    '✓ "{name}" 등록됨 · 이제 run을 실행하세요': '✓「{name}」を登録 · run で起動してください',
    '운영체제': 'OS', 'ARM 32비트': 'ARM 32ビット',
    'CPU를 모르면 대상 머신에서 uname -m을 실행하세요. aarch64는 ARM64(라즈베리파이), armv7l은 ARM 32비트(32비트 라즈베리파이 OS)입니다.':
      'CPU が分からない場合は対象マシンで uname -m を実行してください。aarch64 は ARM64 (Raspberry Pi)、armv7l は ARM 32ビット (32ビットの Raspberry Pi OS) です。',
    '내려받은 파일의 SHA-256이 다릅니다': 'SHA-256 mismatch',
    'PowerShell을 "관리자 권한으로 실행"한 뒤 붙여넣으세요. 내려받은 파일의 SHA-256을 확인하고, Program Files에 설치해 Windows 서비스로 시작합니다.':
      'PowerShell を「管理者として実行」して貼り付けてください。ダウンロードしたファイルの SHA-256 を確認し、Program Files にインストールして Windows サービスとして起動します。',
    '이 서버에는 {file} 파일이 없습니다. 실행 파일을 대상 머신에 직접 복사한 뒤 관리자 PowerShell에서 위 명령을 실행하세요.':
      'このサーバーには {file} がありません。実行ファイルを対象マシンに直接コピーし、管理者 PowerShell で上のコマンドを実行してください。',
    '서버 인증서 지문과 파일의 SHA-256을 확인한 뒤 등록하고 서비스(systemd/launchd)로 시작합니다.':
      'サーバー証明書のピンとファイルの SHA-256 を確認してから登録し、サービス (systemd/launchd) として起動します。',
    '이 서버에는 {file} 파일이 없습니다. 실행 파일을 대상 머신에 직접 복사한 뒤 위 명령을 실행하세요.':
      'このサーバーには {file} がありません。実行ファイルを対象マシンに直接コピーしてから上のコマンドを実行してください。',
    '대상 머신에서 아래 명령을 실행하세요. 토큰은 1회용이며 ': '対象マシンで次のコマンドを実行してください。トークンは1回限りで、',
    '까지 유효합니다.': ' まで有効です。',
    '에이전트는 수집 포트 ': 'エージェントは収集ポート ',
    '로 접속합니다. 이 포트는 대상 머신에서 열려 있어야 합니다.': ' に接続します。対象マシンからこのポートに届く必要があります。',
    '✓ 복사했습니다': '✓ コピーしました', '복사하지 못했습니다. 위 명령을 직접 선택해 복사하세요.': 'コピーできませんでした。上のコマンドを選択してコピーしてください。',
    '서버와 연결이 끊겼습니다. 화면의 값은 {time}에 멈춰 있습니다. 다시 연결하는 중…': 'サーバーとの接続が切れました。画面の値は {time} の時点のものです。再接続しています…',
    '서버에 연결하지 못하고 있습니다. 다시 연결하는 중…': 'サーバーに接続できません。再接続しています…',
    '명령 복사': 'コマンドをコピー', '닫기': '閉じる',
    '처리하지 못했습니다': '処理できませんでした', '만들기': '作成', '버리기': '破棄',
    'http:// 주소는 DSM 관리자 비밀번호가 암호화 없이 전송됩니다. 가능하면 https://(기본 5001 포트)를 쓰세요.':
      'http:// では DSM 管理者パスワードが暗号化されずに送られます。できれば https:// (既定 5001 番ポート) を使ってください。',
    '저장': '保存', '추가': '追加', '연결 확인 중…': '接続を確認中…',
    '전에 확인한 인증서와 다릅니다.': '以前に確認した証明書とは違います。',
    '이 NAS는 자체 서명 인증서를 씁니다. DSM ': 'この NAS は自己署名証明書を使っています。DSM の ',
    '제어판 → 보안 → 인증서': 'コントロールパネル → セキュリティ → 証明書',
    '에서 지문(SHA-256)이 같은지 확인한 뒤 신뢰하세요. 이후로는 이 인증서만 허용합니다.':
      ' で指紋 (SHA-256) が一致することを確認してから信頼してください。以後はこの証明書だけを受け付けます。',
    '이 인증서를 신뢰하고 계속': 'この証明書を信頼して続行', 'NAS 연결 수정': 'NAS 接続の編集',
    'NAS에는 아무것도 설치하지 않습니다. 서버가 DSM API로 10초마다(보는 중에는 1초마다) 상태를 읽습니다.':
      'NAS には何もインストールしません。サーバーが DSM API で10秒ごと (表示中は1秒ごと) に状態を読み取ります。',
    'DSM 주소': 'DSM アドレス',
    'DSM 계정 (administrators 그룹, 2단계 인증 끔 — 모니터링 전용 계정 권장)': 'DSM アカウント (administrators グループ、2段階認証オフ — 監視専用アカウント推奨)',
    '비밀번호 (다시 입력)': 'パスワード (再入力)', '취소': 'キャンセル',
    '시각': '時刻', '1시간': '1時間', '6시간': '6時間', '24시간': '24時間', '7일': '7日', '30일': '30日', '1년': '1年',
    '키 교체 대기 중': 'キー交換待ち', '비밀키 재발급': '秘密鍵を再発行',
    '에이전트가 다음 전송 때 새 키로 바꿉니다': 'エージェントが次の送信時に新しいキーに切り替えます',
    '← 호스트': '← ホスト', '이름 변경': '名前変更', '삭제': '削除', '새 이름': '新しい名前',
    '"{name}"의 비밀키를 새로 발급할까요?\n에이전트가 다음 전송 때 새 키를 받아 저장하고, 그 순간부터 이전 키는 쓸 수 없습니다. 재설치는 필요 없습니다.\n유출된 키의 사본은 이것으로 막히지만, 누군가 그 키로 이미 전송하고 있다면 새 키를 먼저 받아 갈 수 있습니다. 침해가 의심되면 호스트를 삭제하고 다시 등록하세요.':
      '「{name}」の秘密鍵を再発行しますか？\nエージェントは次の送信時に新しいキーを受け取って保存し、その時点で古いキーは使えなくなります。再インストールは不要です。\n漏れたキーの複製はこれで使えなくなりますが、そのキーですでに送信している者がいれば、新しいキーを先に受け取られるおそれがあります。侵害が疑われる場合は、ホストを削除して登録し直してください。',
    '"{name}"를 삭제할까요?\n기록도 모두 지워지고, 이 호스트의 에이전트는 다시 등록해야 합니다.':
      '「{name}」を削除しますか？\n履歴もすべて消え、このホストのエージェントは再登録が必要です。',
    '부하 (1분)': '負荷 (1分)', 'CPU 온도': 'CPU 温度', '네트워크 ↓/↑': 'ネットワーク ↓/↑', '디스크 읽기/쓰기': 'ディスク 読み/書き',
    '사용률': '使用率', '수신': '受信', '송신': '送信', '읽기': '読み取り', '쓰기': '書き込み',
    '코어별 사용률': 'コア別使用率', '성능 코어': '高性能コア', '효율 코어': '高効率コア', '저전력 효율 코어': '低電力高効率コア',
    '{label} {n}개': '{label} {n}個', '{label} {n}스레드': '{label} {n}スレッド', '평균 ': '平均 ', '{n}스레드 평균 {p}': '{n}スレッド 平均 {p}',
    '센서': 'センサー', '이름': '名前', '값': '値', '마운트': 'マウント', '장치': 'デバイス', '파일시스템': 'ファイルシステム',
    '사용': '使用', '전체#size': '合計', '네트워크 인터페이스': 'ネットワークインターフェース', '주소': 'アドレス',
    '디스크 상태 (S.M.A.R.T.)': 'ディスクの状態 (S.M.A.R.T.)', '모델': 'モデル', '상태': '状態', '사용 시간': '使用時間',
    '수명 사용': '寿命消費', '불량/재할당': '不良/代替', '{model} · {c}코어 {th}스레드': '{model} · {c}コア {th}スレッド',
    '가동': '稼働', '에이전트': 'エージェント', '수신 중': '受信中', '대기 중 (깨우지 않음)': 'スタンバイ (起こさない)',
    '정상': '正常', '검사 실패': '検査失敗', '{n}시간': '{n}時間',
    '이미지': 'イメージ', '디스크 R/W': 'ディスク R/W', '호스트': 'ホスト', '실행 중': '実行中',
    'CPU (전체 코어 기준)': 'CPU (全コア基準)', '메모리 합계': 'メモリ合計',
    '추가된 Docker가 없습니다': '追加された Docker がありません',
    '오른쪽 위 "Docker 추가"에서 Docker가 감지된 호스트를 골라 추가하세요.': '右上の「Docker 追加」から、Docker が検出されたホストを選んで追加してください。',
    '← Docker 전체': '← Docker 一覧', 'Docker 추가': 'Docker 追加', 'Docker 화면으로': 'Docker 画面へ', '제거': '外す',
    '"{name}"의 Docker 수집을 멈추고 목록에서 뺄까요?\n지금까지의 컨테이너 기록은 남습니다.':
      '「{name}」の Docker 収集を止めて一覧から外しますか？\nこれまでのコンテナの履歴は残ります。',
    '실행 {a} / 전체 {b}': '実行 {a} / 全 {b}', '오프라인': 'オフライン', 'CPU {cpu} · 메모리 {mem}': 'CPU {cpu} · メモリ {mem}',
    '추가됨': '追加済み', 'Docker 없음': 'Docker なし',
    '컨테이너를 볼 호스트를 고르세요. 에이전트가 Docker를 감지한 호스트만 추가할 수 있습니다. 추가하면 몇 초 안에 수집을 시작하고, 따로 설치하거나 포트를 열 필요는 없습니다.':
      'コンテナを見るホストを選んでください。エージェントが Docker を検出したホストだけ追加できます。数秒で収集が始まり、追加のインストールやポート開放は不要です。',
    '에이전트를 설치한 호스트가 없습니다. 먼저 "호스트 추가"로 연결하세요.': 'エージェントを入れたホストがありません。まず「ホスト追加」から接続してください。',
    '이 호스트에서 지금 이 컨테이너를 찾을 수 없습니다. 기록은 기간을 골라서 볼 수 있습니다.':
      'このホストに現在このコンテナはありません。履歴は期間を選ぶと見られます。',
    '프로세스': 'プロセス', 'CPU (호스트 전체 {n}코어 기준)': 'CPU (ホスト全 {n} コア基準)', '프로세스 수': 'プロセス数',
    '없음': 'なし', '호스트 오프라인 · {ago}': 'ホストがオフライン · {ago}', '메모리 제한': 'メモリ制限',
    '없음 (호스트 전체)': 'なし (ホスト全体)', '{n}코어 중 {u}코어 사용': '{n}コア中 {u}コア使用',
    '디스크 상태': 'ディスク状態', '볼륨 상태': 'ボリューム状態', '✓ 현재 발생 중인 알림이 없습니다.': '✓ 発生中のアラートはありません。', '아직 기록이 없습니다.': 'まだ履歴がありません。',
    '진행 중': '継続中', '종류': '種類', '내용': '内容', '시작': '開始', '경과': '経過', '지속': '継続時間',
    'https://discord.com/api/webhooks/… (비우면 대시보드에만 표시)': 'https://discord.com/api/webhooks/… (空ならダッシュボードにだけ表示)',
    '발생 중': '発生中', '저장했습니다.': '保存しました。', '규칙': 'ルール',
    '0을 넣으면 그 항목은 끕니다. CPU·메모리·온도는 지속 시간 동안 계속 넘을 때만 알립니다. 잠깐 한 번 기준 아래로 내려간 것으로는 시간을 다시 재지 않습니다.':
      '0 にするとその項目はオフです。CPU・メモリ・温度は、継続時間のあいだ超え続けたときだけ通知します。一瞬だけ下回っても、時間の計測はやり直しません。',
    'CPU 사용률 (%)': 'CPU 使用率 (%)', '메모리 사용률 (%)': 'メモリ使用率 (%)', '디스크 사용률 (%)': 'ディスク使用率 (%)',
    'CPU 온도 (℃)': 'CPU 温度 (℃)', '지속 시간 (초)': '継続時間 (秒)', '오프라인 판정 (초)': 'オフライン判定 (秒)',
    '실행 중이던 컨테이너가 멈추면 알림': '実行中のコンテナが止まったら通知',
    '웹훅 (Discord, Slack, 또는 JSON을 받는 주소)': 'Webhook (Discord、Slack、または JSON を受け取る URL)',
    '웹훅 테스트': 'Webhook テスト', '보내는 중…': '送信中…', '테스트 메시지를 보냈습니다.': 'テストメッセージを送りました。', '최근 기록': '最近の履歴',
    '지금 쓰는 비밀번호': '現在のパスワード', '10자 이상': '10文字以上', '한 번 더 입력': 'もう一度入力',
    '비밀번호 변경': 'パスワード変更', '새 비밀번호는 10자 이상이어야 합니다': '新しいパスワードは10文字以上にしてください',
    '지금 비밀번호와 같습니다': '現在のパスワードと同じです', '확인 입력이 다릅니다': '確認入力が一致しません',
    '변경 중…': '変更中…', '✓ 변경했습니다. 다른 기기의 로그인은 모두 종료됐습니다.': '✓ 変更しました。他の端末のログインはすべて終了しました。',
    '현재 비밀번호': '現在のパスワード', '새 비밀번호': '新しいパスワード', '새 비밀번호 확인': '新しいパスワード (確認)',
    '계정': 'アカウント', '관리자': '管理者', '로그아웃': 'ログアウト', '에이전트 통신': 'エージェント通信',
    '불러오는 중…': '読み込み中…',
    '에이전트는 대시보드와 다른 수집 포트로, 이 서버가 만든 인증서로 암호화해 접속합니다. 에이전트는 설치할 때 받은 인증서 지문만 믿고, 요청마다 호스트 비밀키로 서명합니다(키 자체는 보내지 않음).':
      'エージェントはダッシュボードとは別の収集ポートに、このサーバーが作った証明書で暗号化して接続します。エージェントはインストール時に受け取った証明書ピンだけを信頼し、リクエストごとにホストの秘密鍵で署名します (キー自体は送りません)。',
    '수집 주소': '収集アドレス', '인증서 지문': '証明書ピン', '인증서 만료': '証明書の期限', '접속 허용 대역': '接続を許可する範囲',
    '제한 없음 (.env의 MON_AGENT_ALLOW로 제한)': '制限なし (.env の MON_AGENT_ALLOW で制限)', '인증서 교체': '証明書の交換',
    '인증서 키가 유출됐다고 의심될 때 씁니다. 새 인증서를 준비하면 에이전트들이 다음 전송 때 새 지문을 받아 둡니다. 모두 받은 뒤 전환하면 재설치 없이 바뀝니다. 다만 유출된 키로 지금 통신을 가로채고 있는 쪽까지 막지는 못합니다. 그런 정황이 있으면 전환한 뒤 호스트를 삭제하고 에이전트를 다시 등록하세요.':
      '証明書の鍵が漏れた疑いがあるときに使います。新しい証明書を準備すると、エージェントは次の送信時に新しいピンを受け取ります。全台が受け取ってから切り替えれば再インストール不要です。ただし、漏れた鍵ですでに通信を傍受している者までは防げません。その疑いがある場合は、切り替えたあとホストを削除してエージェントを登録し直してください。',
    '새 인증서 준비': '新しい証明書を準備', '새 지문': '新しいピン', '준비된 호스트': '準備済みのホスト',
    '아직 못 받은 호스트: ': '未受信のホスト: ', ' (꺼짐)': ' (オフ)', '준비한 새 인증서를 버릴까요?': '準備した証明書を破棄しますか？', '전환': '切り替え',
    '{n}개 호스트가 새 지문을 아직 받지 못했습니다.\n지금 전환하면 그 호스트들은 접속이 끊기고 에이전트를 다시 설치해야 합니다. 전환할까요?':
      '{n} 台のホストがまだ新しいピンを受け取っていません。\n今切り替えるとそれらは接続できなくなり、エージェントの再インストールが必要です。切り替えますか？',
    '새 인증서로 전환할까요? 이후 새로 설치하는 에이전트는 새 지문을 씁니다.': '新しい証明書に切り替えますか？以後インストールするエージェントは新しいピンを使います。',
    '그래도 전환할까요?': 'それでも切り替えますか？',

    '아이디는 1~64자여야 합니다': 'ユーザー名は1〜64文字にしてください', '비밀번호가 너무 깁니다': 'パスワードが長すぎます',
    '이미 계정이 있습니다': 'アカウントは既にあります', '해당 계정이 없습니다': 'そのアカウントはありません',
    '로그인 시도가 너무 많습니다. 5분 후 다시 시도하세요': 'ログイン試行が多すぎます。5分後にもう一度お試しください',
    '아이디 또는 비밀번호가 올바르지 않습니다': 'ユーザー名またはパスワードが違います',
    '사용률 기준은 0~100 사이여야 합니다 (0 = 끄기)': '使用率の基準は0〜100にしてください (0 = オフ)',
    '온도 기준은 0~150 사이여야 합니다 (0 = 끄기)': '温度の基準は0〜150にしてください (0 = オフ)',
    '시간은 0~86400초 사이여야 합니다': '時間は0〜86400秒にしてください', '오프라인 기준은 20초 이상이어야 합니다': 'オフライン判定は20秒以上にしてください',
    '웹훅 주소는 http(s)://로 시작해야 합니다': 'Webhook URL は http(s):// で始めてください', '웹훅 주소가 없습니다': 'Webhook URL がありません',
    '에이전트 응답 없음': 'エージェントの応答なし', '현재 비밀번호가 올바르지 않습니다': '現在のパスワードが違います',
    '호스트가 없습니다': 'ホストがありません', '이름은 1~64자여야 합니다': '名前は1〜64文字にしてください',
    '이 호스트에서는 Docker가 감지되지 않았습니다': 'このホストでは Docker が検出されていません',
    '에이전트로 등록된 호스트만 비밀키를 바꿀 수 있습니다': '秘密鍵を交換できるのはエージェントのホストだけです',
    '이미 비밀키 교체를 기다리는 중입니다. 에이전트가 다음 전송 때 새 키로 바꿉니다': 'すでにキー交換待ちです。エージェントが次の送信時に切り替えます',
    '이미 새 인증서를 준비했습니다': '新しい証明書は準備済みです', '준비한 새 인증서가 없습니다': '準備した証明書がありません',
    '서버 오류': 'サーバーエラー', '허용되지 않은 출처의 요청입니다': '許可されていないオリジンからのリクエストです',
    '서버에 MON_SECRET_KEY가 설정되지 않아 NAS 비밀번호를 저장할 수 없습니다': 'サーバーに MON_SECRET_KEY が設定されていないため NAS のパスワードを保存できません',
    '저장된 비밀번호가 손상됐습니다': '保存されたパスワードが壊れています',
    '저장된 비밀번호를 풀 수 없습니다 (MON_SECRET_KEY가 바뀌었다면 연결 정보를 다시 입력하세요)': '保存されたパスワードを復号できません (MON_SECRET_KEY を変えた場合は接続情報を入れ直してください)',
    'NAS가 인증서를 보내지 않았습니다': 'NAS が証明書を送ってきませんでした',
    'DSM 로그인 실패: 아이디 또는 비밀번호가 틀렸습니다': 'DSM ログイン失敗: ユーザー名またはパスワードが違います',
    'DSM 로그인 실패: 비활성화된 계정입니다': 'DSM ログイン失敗: 無効なアカウントです',
    'DSM 로그인 실패: 이 계정은 권한이 없습니다': 'DSM ログイン失敗: このアカウントには権限がありません',
    'DSM 로그인 실패: 2단계 인증이 켜진 계정은 쓸 수 없습니다. 모니터링 전용 계정을 만들어 주세요': 'DSM ログイン失敗: 2段階認証が有効なアカウントは使えません。監視専用アカウントを作ってください',
    'DSM 로그인 실패: 이 서버의 IP가 NAS에서 차단됐습니다 (자동 차단 목록 확인)': 'DSM ログイン失敗: このサーバーの IP が NAS でブロックされています (自動ブロックを確認)',
    'DSM 권한 부족: 시스템 정보를 읽으려면 administrators 그룹 계정이 필요합니다': 'DSM 権限不足: システム情報の読み取りには administrators グループのアカウントが必要です',
    'DSM이 세션을 주지 않았습니다': 'DSM がセッションを返しませんでした', 'DSM 세션을 유지할 수 없습니다': 'DSM セッションを維持できません',
    'NAS 주소 형식이 올바르지 않습니다 (예: https://nas.lan:5001)': 'NAS アドレスの形式が正しくありません (例: https://nas.lan:5001)',
    'NAS 주소에는 경로를 빼고 입력하세요 (예: https://nas.lan:5001)': 'NAS アドレスはパスを付けずに入力してください (例: https://nas.lan:5001)',
    'DSM 아이디와 비밀번호를 입력하세요': 'DSM のユーザー名とパスワードを入力してください', 'NAS가 없습니다': 'NAS がありません',
    'Docker 소켓 권한 없음: 에이전트를 root로 실행하거나 docker 그룹에 추가하세요': 'Docker ソケットの権限がありません: エージェントを root で動かすか docker グループに追加してください',
    '시스템': 'システム', '인증서 없음': '証明書なし', '등록 토큰이 유효하지 않거나 만료됐습니다': '登録トークンが無効か期限切れです',
    '(삭제된 호스트)': '(削除されたホスト)', '요청 형식이 올바르지 않습니다': 'リクエストの形式が正しくありません',
    '서버가 DB에 연결할 수 없습니다. 잠시 후 다시 시도하세요': 'サーバーがデータベースに接続できません。しばらくしてからもう一度お試しください',
    '웹훅 주소를 다시 입력하세요': 'Webhook URL を入力し直してください',
    '이 웹훅 주소는 쓸 수 없습니다 (링크 로컬·메타데이터 주소)': 'この Webhook URL は使えません (リンクローカル・メタデータのアドレス)',
    '웹훅 주소에 연결할 수 없습니다 (자세한 원인은 서버 로그에 있습니다)': 'Webhook URL に接続できません (詳しい原因はサーバーログにあります)',
    'NAS에 연결할 수 없습니다. 주소와 포트를 확인하세요 (자세한 원인은 서버 로그에 있습니다)': 'NAS に接続できません。アドレスとポートを確認してください (詳しい原因はサーバーログにあります)',
    '새 인증서를 아직 받지 않은 온라인 에이전트가 있습니다. 바꾸면 이 호스트들은 에이전트를 다시 설치해야 합니다':
      '新しい証明書をまだ受け取っていないオンラインのエージェントがあります。今切り替えると、それらのホストはエージェントの再インストールが必要です',
    'CPU 사용률 {1}% (기준 {2}%, {3} 이상)': 'CPU 使用率 {1}% (基準 {2}%、{3}以上)',
    '메모리 사용률 {1}% (기준 {2}%, {3} 이상)': 'メモリ使用率 {1}% (基準 {2}%、{3}以上)',
    'CPU 온도 {1}°C (기준 {2}°C, {3} 이상)': 'CPU 温度 {1}°C (基準 {2}°C、{3}以上)',
    '디스크 {1} 사용률 {2}% (기준 {3}%)': 'ディスク {1} 使用率 {2}% (基準 {3}%)',
    '디스크 {1} ({2}) S.M.A.R.T. 검사 실패': 'ディスク {1} ({2}) S.M.A.R.T. 検査失敗',
    '디스크 {1} ({2}) 상태 이상: {3}': 'ディスク {1} ({2}) の異常: {3}', '볼륨 {1} 상태 이상: {2}': 'ボリューム {1} の異常: {2}',
    '스토리지 풀 {1} 상태 이상: {2}': 'ストレージプール {1} の異常: {2}', '스토리지 풀 {1}': 'ストレージプール {1}',
    '비활성화됨': '無効化済み', '지원되지 않는 드라이브': '未対応のドライブ', '다른 풀의 드라이브': '別のプールのドライブ', '경고': '警告', '불량 섹터 경고': '不良セクターの警告', '수명 경고': '寿命の警告',
    'S.M.A.R.T. 테스트 중': 'S.M.A.R.T. テスト中', '성능 테스트 중': '性能テスト中', '삭제 중': '消去中', '상태를 알 수 없음': '状態不明', '시스템 파티션 실패': 'システムパーティションエラー', '저하됨': '劣化',
    '고장': 'クラッシュ', '위험': '重大', '고장 임박': '故障の恐れ', '비정상': '異常', '테스트 실패': 'テスト失敗', '접근 오류': 'アクセスエラー', '드라이브 슬롯이 꺼짐': 'ドライブスロット無効',
    '성능 저하 (드라이브 이상)': '劣化 (ドライブ異常)', '손상 가능성': 'クラッシュの可能性', 'SSD 캐시를 찾을 수 없음': 'SSD キャッシュが見つかりません', '읽기 전용': '読み取り専用', '손상됨': 'クラッシュ',
    '조합 실패': '構成失敗', '드라이브를 찾을 수 없음': 'ドライブが見つかりません', '볼륨을 찾을 수 없음': 'ボリュームが見つかりません', '주의': '注意', '메타데이터 공간 부족': 'メタデータ領域不足', '비정상 종료 감지': '異常終了を検出',
    '파일 시스템 오류': 'ファイルシステムエラー', '불량 섹터': '不良セクター', '최적화 필요': '最適化が必要', '호환되지 않는 드라이브': '互換性のないドライブ', '다른 NAS에서 옮긴 드라이브': '別の NAS から移したドライブ',
    '조합 대기': '構成待ち', '다른 NAS의 풀': '別の NAS のプール', '복구 중': '修復中', '드라이브 교체 중': 'ドライブ交換中', '데이터 스크러빙 중': 'データスクラブ中', '최적화 중': '最適化中', '확장 중': '拡張中',
    'RAID 변경 중': 'RAID 変更中', '검사 중': 'チェック中', '조합 중': '構成中', '만드는 중': '作成中', '제거 중': '削除中', '분리 중': '取り外し中', '조각 모음 중': 'デフラグ中', '작업 중': '処理中',
    '컨테이너 {1} 중지됨 ({2})': 'コンテナ {1} 停止 ({2})',
    '비밀번호는 {1}자 이상이어야 합니다': 'パスワードは{1}文字以上にしてください',
    'NAS 인증서를 신뢰할 수 없습니다 (자체 서명). 지문을 확인하고 신뢰해 주세요: {1}': 'NAS の証明書を信頼できません (自己署名)。指紋を確認して信頼してください: {1}',
    'NAS 인증서가 바뀌었습니다 (지문 {1}). 의도한 변경이면 연결 정보를 다시 저장하세요': 'NAS の証明書が変わりました (指紋 {1})。意図した変更なら接続情報を保存し直してください',
    'NAS에 연결할 수 없습니다: {1}': 'NAS に接続できません: {1}',
    'DSM 오류 {1}': 'DSM エラー {1}', 'DSM 응답 {1}': 'DSM 応答 {1}', 'DSM 응답을 해석할 수 없습니다: {1}': 'DSM の応答を解釈できません: {1}',
    '전송 실패: {1}': '送信失敗: {1}', '응답 {1}': '応答 {1}',
    '작게 (1/3)': '小 (1/3)',
    '중간 (1/2)': '中 (1/2)',
    '크게 (2/3)': '大 (2/3)',
    '전체 너비': '全幅',
    '네트워크 수신': 'ネットワーク受信',
    '네트워크 송신': 'ネットワーク送信',
    '디스크 읽기': 'ディスク読み取り',
    '디스크 쓰기': 'ディスク書き込み',
    '새 대시보드': '新しいダッシュボード',
    '대시보드': 'ダッシュボード',
    '대시보드가 없습니다': 'ダッシュボードがありません',
    '"새 대시보드"를 만들고, 보고 싶은 호스트·컨테이너의 지표를 숫자나 그래프로 골라 배치하세요.': '「新しいダッシュボード」を作り、見たいホスト・コンテナの指標を数値やグラフで配置してください。',
    '위젯 {n}개': 'ウィジェット {n} 個',
    '위젯 추가': 'ウィジェットを追加',
    '← 대시보드': '← ダッシュボード',
    '대시보드 "{name}"를 삭제할까요?': 'ダッシュボード「{name}」を削除しますか?',
    '편집 완료': '編集を終了',
    '편집': '編集',
    '위젯이 없습니다': 'ウィジェットがありません',
    '"위젯 추가"로 숫자나 그래프를 넣으세요.': '「ウィジェットを追加」で数値やグラフを置いてください。',
    '"편집"을 누른 뒤 "위젯 추가"로 숫자나 그래프를 넣으세요.': '「編集」を押してから「ウィジェットを追加」で数値やグラフを置いてください。',
    '앞으로': '前へ',
    '뒤로': '後ろへ',
    '수정': '編集',
    '이 위젯을 삭제할까요?': 'このウィジェットを削除しますか?',
    '비우면 자동': '空欄なら自動',
    '기간': '期間',
    '그래프': 'グラフ',
    '숫자': '数値',
    '고를 수 있는 대상이 없습니다': '選べる対象がありません',
    '{n}개 선택 (최대 {max}개, 둘 이상이면 한 그래프에 겹쳐 그립니다)': '{n} 個選択 (最大 {max} 個、2 つ以上は 1 つのグラフに重ねて描きます)',
    '대상을 하나 이상 고르세요': '対象を 1 つ以上選んでください',
    '한 그래프의 대상은 최대 {n}개입니다': '1 つのグラフの対象は最大 {n} 個です',
    '위젯 수정': 'ウィジェットの編集',
    '형태': '形式',
    '대상': '対象',
    '지표': '指標',
    '크기': 'サイズ',
    '그래프 옆의 숫자 위젯은 윗줄이 차면 아랫줄에 이어서 놓입니다.': 'グラフの横の数値ウィジェットは、1段目が埋まると2段目に続けて並びます。',
    '제목 (선택)': 'タイトル (任意)',
    '대시보드 이름은 1~64자여야 합니다': 'ダッシュボード名は 1〜64 文字にしてください',
    '위젯은 대시보드마다 최대 48개입니다': 'ウィジェットはダッシュボードごとに最大 48 個です',
    '위젯 ID가 올바르지 않습니다': 'ウィジェット ID が正しくありません',
    '위젯 제목은 64자까지입니다': 'ウィジェットのタイトルは 64 文字までです',
    '위젯 크기가 올바르지 않습니다': 'ウィジェットのサイズが正しくありません',
    '숫자 위젯은 대상이 하나여야 합니다': '数値ウィジェットの対象は 1 つです',
    '그래프 위젯의 대상은 1~8개입니다': 'グラフウィジェットの対象は 1〜8 個です',
    '그래프 기간이 올바르지 않습니다': 'グラフの期間が正しくありません',
    '위젯 종류가 올바르지 않습니다': 'ウィジェットの種類が正しくありません',
    '위젯 대상이 올바르지 않습니다': 'ウィジェットの対象が正しくありません',
    '한 위젯에 호스트와 컨테이너를 섞을 수 없습니다': '1 つのウィジェットにホストとコンテナを混ぜられません',
    '이 대상에 쓸 수 없는 지표입니다': 'この対象には使えない指標です',
    '대시보드는 최대 50개입니다': 'ダッシュボードは最大 50 個です',
    'P코어': 'Pコア', 'E코어': 'Eコア', '평균': '平均', '최고': '最高',
  },
};

function t(s, vars) {
  const table = I18N[LANG];
  // 'text#context' tells apart one Korean word with two meanings.
  let out = (table && table[s]) ?? s.replace(/#\w+$/, '');
  if (vars) out = out.replace(/\{(\w+)\}/g, (m, k) => (k in vars ? String(vars[k]) : m));
  return out;
}

// Messages the server writes with values in them. Each Korean pattern maps to
// a t() key whose {1}, {2}… are the captured parts.
const SERVER_PATTERNS = [
  [/^CPU 사용률 (\d+)% \(기준 (\d+)%, (.+) 이상\)$/, 'CPU 사용률 {1}% (기준 {2}%, {3} 이상)'],
  [/^메모리 사용률 (\d+)% \(기준 (\d+)%, (.+) 이상\)$/, '메모리 사용률 {1}% (기준 {2}%, {3} 이상)'],
  [/^CPU 온도 (\d+)°C \(기준 (\d+)°C, (.+) 이상\)$/, 'CPU 온도 {1}°C (기준 {2}°C, {3} 이상)'],
  [/^디스크 (.+) 사용률 (\d+)% \(기준 (\d+)%\)$/, '디스크 {1} 사용률 {2}% (기준 {3}%)'],
  [/^디스크 (.+) \((.*)\) S\.M\.A\.R\.T\. 검사 실패$/, '디스크 {1} ({2}) S.M.A.R.T. 검사 실패'],
  [/^디스크 (.+) \((.*)\) 상태 이상: (.+)$/, '디스크 {1} ({2}) 상태 이상: {3}'],
  [/^볼륨 (.+) 상태 이상: (.+)$/, '볼륨 {1} 상태 이상: {2}'],
  [/^스토리지 풀 (.+) 상태 이상: (.+)$/, '스토리지 풀 {1} 상태 이상: {2}'],
  [/^스토리지 풀 (\S+)$/, '스토리지 풀 {1}'],
  [/^컨테이너 (.+) 중지됨 \((.+)\)$/, '컨테이너 {1} 중지됨 ({2})'],
  [/^비밀번호는 (\d+)자 이상이어야 합니다$/, '비밀번호는 {1}자 이상이어야 합니다'],
  [/^NAS 인증서를 신뢰할 수 없습니다 \(자체 서명\)\. 지문을 확인하고 신뢰해 주세요: (.+)$/, 'NAS 인증서를 신뢰할 수 없습니다 (자체 서명). 지문을 확인하고 신뢰해 주세요: {1}'],
  [/^NAS 인증서가 바뀌었습니다 \(지문 (.+)\)\. 의도한 변경이면 연결 정보를 다시 저장하세요$/, 'NAS 인증서가 바뀌었습니다 (지문 {1}). 의도한 변경이면 연결 정보를 다시 저장하세요'],
  [/^NAS에 연결할 수 없습니다: (.+)$/, 'NAS에 연결할 수 없습니다: {1}'],
  [/^DSM 오류 (\d+)$/, 'DSM 오류 {1}'],
  [/^DSM 응답을 해석할 수 없습니다: (.+)$/, 'DSM 응답을 해석할 수 없습니다: {1}'],
  [/^DSM 응답 (.+)$/, 'DSM 응답 {1}'],
  [/^전송 실패: (.+)$/, '전송 실패: {1}'],
  [/^응답 (.+)$/, '응답 {1}'],
  [/^(P코어|E코어|CPU) (평균|최고)$/, '{1} {2}'], // macOS sensor groups
];

// Server durations ("5분", "1시간 5분") in the current language.
function tDur(s) {
  let m;
  if ((m = s.match(/^(\d+)초$/))) return t('{n}초', { n: m[1] });
  if ((m = s.match(/^(\d+)분$/))) return t('{m}분', { m: m[1] });
  if ((m = s.match(/^(\d+)시간 (\d+)분$/))) return t('{h}시간 {m}분', { h: m[1], m: m[2] });
  if ((m = s.match(/^(\d+)일 (\d+)시간$/))) return t('{d}일 {h}시간', { d: m[1], h: m[2] });
  return s;
}

// tServer translates a message the server wrote in Korean (an API error, an
// alert, a collection error). Unknown text is shown as it came.
function tServer(msg) {
  if (!msg || LANG === 'ko') return msg;
  const table = I18N[LANG];
  if (table[msg]) return table[msg];
  for (const [re, key] of SERVER_PATTERNS) {
    const m = msg.match(re);
    if (!m) continue;
    const vars = {};
    m.slice(1).forEach((v, i) => { vars[i + 1] = tServer(tDur(v)); });
    return t(key, vars);
  }
  // A Go *url.Error wraps the real message: `Post "https://nas:5001/…": NAS
  // 인증서가 바뀌었습니다 …`. Translate the message, keep the request part.
  const w = msg.match(/^([A-Za-z]+ "[^"]*": )([\s\S]+)$/);
  if (w) {
    const inner = tServer(w[2]);
    if (inner !== w[2]) return w[1] + inner;
  }
  return msg;
}

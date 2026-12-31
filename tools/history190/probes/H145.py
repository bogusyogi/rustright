from pathlib import Path
import csv

# Complete row set restored by 2e11df14dd; keep this list explicit so a later
# catalogue edit cannot silently drop a historical bug.
EXPECTED = ["L1","L6","L7","L9","L10","L11","L19","L20","L22","L23","L24","L25","L26","L27","L28","L29","L31","L33","L34","L35","L36","L38","L40","L41","L42","L45","L46","L47","L48","L53","L55","L57","L59","L66","L67","L69","L71","L74","L75","L80","L81","L82","L83","L84","L85","L86","L87","L90","L91","L93","L94","L95","L96","L97","L98","L99","L100","L101","L102","L103","L104","L105","L111","L112","L113","L114","L115","L116","L117","L118","L119","L120","L121","L122","L123","L124","L125","L126","L127","L128","L129","L130","L131","L132","L133","L134","L135","L136","L137","L138","L139","L140","L141","L142","L143","L144","L145","L146","L147","L148","L149","L150","L151","L152","L153","L154","L155","L156","L157","L158","L159","L160","L161","L162","L163","L164","L165","L166","L167","L168","L169","L170","L171","L172","L174","L175","L176","L177","L178","L179","L180","L181","L182","L183","L184","L185","L186","L187","L188","L189","L190","L191","L192","L193","L194","L195","L196","L197","L198","L200","L201","L202","L203","L204","L205","L206","L207","L208","L212","L213","L214","LR2-2","LR2-3","LR2-4","LR2-5","LR2-7","LR2-11","LR10-1","LR10-2","LR10-3","LR10-4","LR10-5","LR10-6","LR10-8","LR10-9","LR12-err1","LR12-err3","LR16.3-b1","LR16.3-b2","LR16.3-b3","LR16.3-b4","LR17A-1","LR17A-3","LR17A-4","LR17A-5","LR17A-6","LR17A-7","LR17A-9","LR19N-1","LR19N-2","LR19N-3","LR19N-4","LR19N-6","S7.4-4","S7.4-5","S7.4-10","S7.4-11","S7.4-12","S12.4-1","S12.4-2","S12.4-4","S12.4-5","S12.4-7","S12.4-8","S12.4-10","L0","L2","L3","L4","L5","L8","L12","L13","L14","L15","L16","L17","L18","L21","L30","L32","L37","L39","L43","L44","L49","L50","L51","L52","L54","L56","L58","L60","L61","L62","L63","L64","L65","L68","L70","L72","L73","L76","L77","L78","L79","L88","L89","L92","L106","L107","L108","L109","L110","L173","L199","L209","L210","L211","LR2-1","LR2-6","LR2-8","LR2-9","LR2-10","LR2-12","LR2-13","LR10-7","LR12-err2","LR17A-2","LR17A-8","LR17A-10","LR17B-1","LR17B-2","LR17B-3","LR17B-4","LR17B-5","LR17B-6","LR17B-7","LR17B-8","LR19N-5","S7.4-1","S7.4-2","S7.4-3","S7.4-6","S7.4-7","S7.4-8","S7.4-9","S7.4-13","S7.4-14","S12.4-3","S12.4-6","S12.4-9","L215","L216","L217","L218","L219","L220","L221","L222","L223","L224","L225","L226","L227","L228","L229","L230","L231","L232","L233","L234","L235","L236","L237","L238","L239","L240","L241","L242","L243","L244","L245","L246","L247","L248","L249","L250","L251","L252","L253","L254","L255","L256","L257","L258","L259","L260","L261","L262","L263","L264","L265","L266","L267","L268","L269","L270","L271","L272","L273","L274","L275","L276","L277","L278","L279","L280","L281","L282","LG1","LG2","LG3","LG4","L283","L284","L285","L286","L288","L289","L290","L291","L292","L293","L294","L295","L296","L297","L298","L299","L300","L287"]
path = Path('qualification-gate/src/e2e/testdata/failures.csv')
if not path.is_file():
    print('H145: restored failure catalogue is missing')
    raise SystemExit(1)
rows = list(csv.DictReader(path.open(encoding='utf-8')))
by_id = {row.get('id', ''): row for row in rows}
missing = [case for case in EXPECTED if case not in by_id]
if missing:
    print('H145: restored catalogue rows missing: ' + ','.join(missing[:12]))
    raise SystemExit(1)
empty = [case for case in EXPECTED if not by_id[case].get('tests', '').strip()]
if empty:
    print('H145: restored rows without executable witness: ' + ','.join(empty[:12]))
    raise SystemExit(1)
if len(rows) < len(EXPECTED):
    print(f'H145: catalogue shrank from {len(EXPECTED)} rows to {len(rows)}')
    raise SystemExit(1)

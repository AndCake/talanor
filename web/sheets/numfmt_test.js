// Run with: deno test web/
import { assertEquals } from '../docs/testutil.js';
import { formatValue, adjustDecimals, dateToSerial } from './numfmt.js';

const f = (v, code) => (formatValue(v, code) || { text: 'null' }).text;

Deno.test('number formats', () => {
  assertEquals(f(1234.567, '#,##0.00'), '1,234.57');
  assertEquals(f(-1234.5, '#,##0'), '-1,235');
  assertEquals(f(0.256, '0%'), '26%');
  assertEquals(f(0.256, '0.00%'), '25.60%');
  assertEquals(f(1234.5, '#,##0.00 [$€-407]'), '1,234.50 €');
  assertEquals(f(1234.5, '[$$-409]#,##0.00'), '$1,234.50');
  assertEquals(f(-5, '#,##0.00;[Red](#,##0.00)'), '(5.00)');
  assertEquals(formatValue(-5, '#,##0.00;[Red](#,##0.00)').color, '#c00000');
  assertEquals(f(0, '0.00;-0.00;"zero"'), 'zero');
  assertEquals(f(12345.678, '0.00E+00'), '1.23E+04');
  assertEquals(f(3.5, '0.0#'), '3.5');
  assertEquals(f(7, '000'), '007');
  assertEquals(f(1500000, '#,##0,"k"'), '1,500k');
  assertEquals(f('text', '0.00'), 'null');
  assertEquals(f(5, ''), 'null');
});

Deno.test('date formats', () => {
  const d = dateToSerial(2026, 11, 5) + (14 * 60 + 7) / 1440;
  assertEquals(f(d, 'yyyy-mm-dd'), '2026-11-05');
  assertEquals(f(d, 'dd.mm.yyyy'), '05.11.2026');
  assertEquals(f(d, 'd mmmm yyyy'), '5 November 2026');
  assertEquals(f(d, 'ddd, mmm d'), 'Thu, Nov 5');
  assertEquals(f(d, 'hh:mm'), '14:07');
  assertEquals(f(d, 'h:mm AM/PM'), '2:07 PM');
  assertEquals(f(1.5, '[h]:mm'), '36:00');
  assertEquals(f(45000, 'yyyy-mm-dd'), '2023-03-15');
});

Deno.test('decimal buttons', () => {
  assertEquals(adjustDecimals('#,##0', 1), '#,##0.0');
  assertEquals(adjustDecimals('#,##0.00 [$€-407]', -1), '#,##0.0 [$€-407]');
  assertEquals(adjustDecimals('0.0%', -1), '0%');
  assertEquals(adjustDecimals('', 1), '0.0');
  assertEquals(adjustDecimals('yyyy-mm-dd', 1), 'yyyy-mm-dd');
});

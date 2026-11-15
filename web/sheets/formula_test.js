// Run with: deno test web/
import { assertEquals } from '../docs/testutil.js';
import { Sheet, display, shiftFormula, colName, colIndex } from './formula.js';
import { parseCSV, toCSV, parseTSV } from './csv.js';

function sheet(cells) {
  const m = new Map();
  for (const [a, v] of Object.entries(cells)) {
    const r = +a.match(/\d+/)[0] - 1, c = colIndex(a.match(/[A-Z]+/)[0]);
    m.set(r + ':' + c, v);
  }
  const s = new Sheet((r, c) => m.get(r + ':' + c));
  return (a) => {
    const r = +a.match(/\d+/)[0] - 1, c = colIndex(a.match(/[A-Z]+/)[0]);
    return display(s.value(r, c));
  };
}

Deno.test('column names', () => {
  assertEquals([0, 25, 26, 701, 702].map(colName), ['A', 'Z', 'AA', 'ZZ', 'AAA']);
  assertEquals(['A', 'Z', 'AA', 'ZZ', 'AAA'].map(colIndex), [0, 25, 26, 701, 702]);
});

Deno.test('arithmetic and functions', () => {
  const v = sheet({
    A1: '1', A2: '2', A3: '3.5', A4: 'text', A5: '',
    B1: '=SUM(A1:A5)', B2: '=AVERAGE(A1:A3)', B3: '=A1+A2*A3^2', B4: '=-A1+10%',
    B5: '=A4&" "&A1', B6: '=IF(A1>0,"pos","neg")', B7: '=1/0', B8: '=IFERROR(1/0,"x")',
    B9: '=COUNT(A1:A5)', B10: '=COUNTA(A1:A5)', B11: '=ROUND(2.345,2)', B12: '=MAX(A1:A3)-MIN(A1:A3)',
    B13: '=SUMIF(A1:A3,">1")', B14: '=COUNTIF(A1:A4,"t*")', B15: '=A4+1', B16: '=FOO(1)',
    B17: '=B18', B18: '=B17', B19: '=(1+2', B20: '=0.1+0.2', B21: '=UPPER(LEFT(A4,2))', B22: '=1=1',
    B23: '=SUM(1;2;3)', B24: '="a"<"B"', B25: '=AND(TRUE,A1>0)', B26: '=MOD(-3,2)',
  });
  const want = {
    B1: '6.5', B2: '2.166666667', B3: '25.5', B4: '-0.9', B5: 'text 1', B6: 'pos', B7: '#DIV/0!', B8: 'x',
    B9: '3', B10: '4', B11: '2.35', B12: '2.5', B13: '5.5', B14: '1', B15: '#VALUE!', B16: '#NAME?',
    B17: '#CYCLE!', B18: '#CYCLE!', B19: '#ERROR!', B20: '0.3', B21: 'TE', B22: 'TRUE',
    B23: '6', B24: 'TRUE', B25: 'TRUE', B26: '1',
  };
  for (const [k, w] of Object.entries(want)) assertEquals(v(k), w, k);
});

Deno.test('lookups', () => {
  const v = sheet({
    A1: 'apple', B1: '1', A2: 'banana', B2: '2', A3: 'cherry', B3: '3',
    C1: '=VLOOKUP("banana",A1:B3,2,FALSE)', C2: '=VLOOKUP("kiwi",A1:B3,2,FALSE)',
    C3: '=INDEX(A1:B3,3,1)', C4: '=MATCH("cherry",A1:A3,0)', C5: '=VLOOKUP(2.5,B1:B3,1)',
  });
  assertEquals([v('C1'), v('C2'), v('C3'), v('C4'), v('C5')], ['2', '#N/A', 'cherry', '3', '2']);
});

Deno.test('shifting references', () => {
  assertEquals(shiftFormula('SUM(A1:A10)+B5', 'r', 2, 1), 'SUM(A1:A11)+B6');
  assertEquals(shiftFormula('A1+$C$3', 'c', 1, 2), 'A1+$E$3');
  assertEquals(shiftFormula('A1+A3+A4', 'r', 2, -1), 'A1+#REF!+A3');
  assertEquals(shiftFormula('"A3"&A3', 'r', 0, 1), '"A3"&A4');
});

Deno.test('csv', () => {
  const { rows, delim } = parseCSV('a;b;"c;d"\r\n1;"x ""y""";\n');
  assertEquals(delim, ';');
  assertEquals(rows, [['a', 'b', 'c;d'], ['1', 'x "y"', '']]);
  assertEquals(toCSV([['a', 'b,c', '=SUM(A1,B1)'], ['', 'line\nbreak']]), 'a,"b,c","=SUM(A1,B1)"\n,"line\nbreak"\n');
  assertEquals(parseCSV(toCSV([['x', '"q"']])).rows, [['x', '"q"']]);
  assertEquals(parseTSV('1\t2\n3\t4\n'), [['1', '2'], ['3', '4']]);
});

Deno.test('moving formulas', async () => {
  const { moveFormula } = await import('./formula.js');
  assertEquals(moveFormula('A1+$B$2+C$3', 1, 1), 'B2+$B$2+D$3');
  assertEquals(moveFormula('A1', -1, 0), '#REF!');
});

Deno.test('csv survives the round trip through Yjs', async () => {
  const { csvToYDoc, yDocToCSV } = await import('./main.js');
  const csv = 'Item;Price;Total\nApples;1.5;"=B2*2"\n;;\n';
  // Empty trailing rows are dropped; the delimiter is kept.
  assertEquals(yDocToCSV(csvToYDoc(csv)), 'Item;Price;Total\nApples;1.5;=B2*2\n');
  assertEquals(yDocToCSV(csvToYDoc('')), '');
});

Deno.test('references to other sheets', async () => {
  const { Sheet, display, shiftFormula, renameSheetRefs } = await import('./formula.js');
  const data = { Data: { '0:0': '5', '1:0': '7' }, Calc: { '0:0': "=Data!A1*2+SUM(Data!A1:A2)", '1:0': "='Data'!A2", '2:0': '=Nope!A1', '3:0': '=Calc!A4' } };
  const busy = new Set();
  const sheets = {};
  for (const name of Object.keys(data)) {
    sheets[name] = new Sheet((r, c) => data[name][r + ':' + c], { busy, resolve: (n) => sheets[Object.keys(sheets).find((k) => k.toLowerCase() === n.toLowerCase())] });
  }
  assertEquals([0, 1, 2, 3].map((r) => display(sheets.Calc.value(r, 0))), ['22', '7', '#REF!', '#CYCLE!']);
  // Inserting a row on Data moves references to Data only.
  assertEquals(shiftFormula('Data!A2+A2', 'r', 1, 1, { sheet: 'Data', same: false }), 'Data!A3+A2');
  assertEquals(shiftFormula("'Data'!A2+A2", 'r', 1, 1, { sheet: 'Data', same: true }), "'Data'!A3+A3");
  assertEquals(renameSheetRefs("Data!A1+'data'!B2+A1", 'Data', 'My data'), "'My data'!A1+'My data'!B2+A1");
});

Deno.test('ranges on other sheets shift as a whole', async () => {
  const { shiftFormula } = await import('./formula.js');
  assertEquals(shiftFormula('SUM(Data!B2:B3)+B2', 'r', 1, 1, { sheet: 'Data', same: false }), 'SUM(Data!B3:B4)+B2');
});

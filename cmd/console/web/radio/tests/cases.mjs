// SPDX-License-Identifier: GPL-3.0-or-later
// Which CHIRP test images each ported driver is checked against, and the
// CHIRP class each JS model maps to. Copyright 2026 sworrl.

export const UV5R_CLASSES = [
  ['BaofengUV5RGeneric', 'uv5r'], ['BaofengUV5GPro', 'uv5gpro'], ['BaofengF11Radio', 'f11'], ['BaofengUV82Radio', 'uv82'],
  ['Radioddity82X3Radio', 'uv82x3'], ['BaofengUV6Radio', 'uv6'], ['IntekKT980Radio', 'kt980hp'], ['BaofengBFF8HPRadio', 'bff8hp'],
  ['BaofengUV82HPRadio', 'uv82hp'], ['RadioddityUV5RX3Radio', 'uv5rx3'], ['RadioddityGT5RRadio', 'gt5r'], ['RadioddityUV5GRadio', 'uv5g'],
];
const UV5R_IMAGES = ['Baofeng_UV-5R.img', 'Baofeng_F-11.img', 'Baofeng_UV-5G_Pro.img', 'Radioddity_UV-5G.img'];

export const UV17PRO_IMAGES = [
  ['Baofeng_UV-17Pro.img', 'UV17Pro'], ['Baofeng_UV-17ProGPS.img', 'UV17ProGPS'], ['Baofeng_5RM.img', 'BF5RM'],
  ['Baofeng_BF-F8HP-PRO.img', 'F8HPPro'], ['Baofeng_GM-21.img', 'BaofengGM21'], ['Baofeng_GM-5RH.img', 'GM5RH'],
  ['Baofeng_K6.img', 'BFK6'], ['Baofeng_UV-28Plus.img', 'UV28Plus'], ['Baofeng_UV-5G_Mini.img', 'UV5GMini'],
  ['Baofeng_UV-5RM_Plus.img', 'BaofengUV5RMPlus'], ['Baofeng_UV-5R_Mini.img', 'UV5RMini'],
  ['Radioddity_GM-30_Plus.img', 'RadioddityGM30Plus'], ['Radioddity_GM-30_Pro.img', 'RadioddityGM30Pro'],
];
export const UV17_IMAGES = [['Baofeng_UV-17.img', 'UV17'], ['Baofeng_UV-13Pro.img', 'UV13Pro']];
export const UV5X3_IMAGES = [['BTECH_UV-5X3.img', 'UV5X3']];

// cases: {id, img, module, rclass, family, model}
export function allCases(drivers) {
  const out = [];
  const tag = (s) => s.replace(/[^A-Za-z0-9]+/g, '_');
  // UV-5R family: every image through every class (same memory map), which
  // also exercises tri-power, the other charsets and UV-6 numbering.
  for (const img of UV5R_IMAGES) for (const [rclass, model] of UV5R_CLASSES) {
    out.push({ id: `uv5r_${tag(img)}_${model}`, img, module: 'uv5r', rclass, family: 'uv5r', model });
  }
  const add = (list, module, family) => {
    const d = drivers[family];
    if (!d) return;
    for (const [img, rclass] of list) {
      const m = d.models.find(x => x.rclass === rclass);
      if (m) out.push({ id: `${family}_${tag(img)}`, img, module, rclass, family, model: m.id });
    }
  };
  add(UV5X3_IMAGES, 'uv5x3', 'uv5x3');
  add(UV17PRO_IMAGES, 'baofeng_uv17Pro', 'uv17pro');
  add(UV17_IMAGES, 'baofeng_uv17', 'uv17');
  return out;
}

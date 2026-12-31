namespace Shop;

// Callers write total.Format() and never name this class.
public static class MoneyExtensions
{
    public static string Format(this Money money) => money.Amount.ToString("0.00");
}
